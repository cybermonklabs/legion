import { afterEach, beforeAll, expect, test } from "bun:test";
import { mkdirSync, readFileSync, readlinkSync, realpathSync } from "node:fs";
import { createConnection, createServer, type Server, type Socket } from "node:net";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptFunctions,
  sourcedLibraries,
} from "./script-functions";

// envoy-session-states.sh's check 2 stops natsd for minutes and starts it again with restart_natsd,
// on the address and the port natsd's first start reported (-a "$nats_host" -p "$nats_port"). That
// address is one natsd claimed for the script (-claim-for $$), never 127.0.0.1 on Linux, so another
// stack's server that the kernel gives the port on 127.0.0.1 while natsd is down neither takes the
// restart's port nor answers the run's clients. No CI job runs the script
// (.github/e2e-scripts.json lists it under elsewhere), so this file runs its restart: the script's
// own start_natsd and restart_natsd, with the script's helpers they call and lib/rig.sh, which the
// script sources, against a natsd built from this checkout. The shell stops natsd; a listener of
// the test's own then holds 127.0.0.1 at natsd's port for the whole restart; and restart_natsd must
// bring natsd back ready, its log's newest client line naming the same address and port as before,
// with nothing reaching the holder. A restart on 127.0.0.1 cannot bind the held port, so natsd is
// never ready again and the row fails at its readiness assertion, naming the restart's refusal and
// natsd's log.
//
// It runs on Linux alone: elsewhere natsd's address is 127.0.0.1, which every server there shares.
// Each wait of the test is @legion/test-fixtures/wait's, which gives up before the command's
// --timeout ends the row; the shell's waits are the script's own (await_start and wait_until, with
// the script's bounds).

const script = join(import.meta.dir, "..", "envoy-session-states.sh");
const root = join(import.meta.dir, "..", "..", "..");
const envoy = join(root, "packages", "envoy");
const fn = scriptFunctions(script);
// lib/rig.sh, as the script sources it: start_process and report_address, and stop_pid through the
// lib/process-tree.sh it sources, each run with the rest of its library.
const rig = sourcedLibraries(script).find((path) => path === join(import.meta.dir, "rig.sh"));
if (rig === undefined) throw new Error("envoy-session-states.sh no longer sources lib/rig.sh");

// The script's work directory: natsd is built where the script builds it ($work/bin/natsd), and
// its log is the script's ($evidence/logs/natsd.log).
const dir = temporaryDirectory("envoy-session-states-restart");
const natsd = join(dir, "bin", "natsd");
const loopbackhost = join(dir, "bin", "loopbackhost");
const log = join(dir, "evidence", "logs", "natsd.log");

const gate = hostGate({
  programs: ["bash", "go"],
  reason:
    process.platform === "linux"
      ? ""
      : `natsd's address on this host's ${process.platform} is 127.0.0.1, which every server there shares; it runs on linux.`,
});

beforeAll(() => {
  if (gate.missing) return;
  mkdirSync(join(dir, "bin"));
  const build = Bun.spawnSync(["go", "build", "-o", natsd, "./internal/testnats/cmd/natsd"], {
    cwd: envoy,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (build.exitCode !== 0) {
    throw new Error(`build natsd: ${build.stdout.toString()}${build.stderr.toString()}`);
  }
  const loopbackhostBuild = Bun.spawnSync(
    ["go", "build", "-o", loopbackhost, "./internal/testnats/cmd/loopbackhost"],
    {
      cwd: envoy,
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  if (loopbackhostBuild.exitCode !== 0) {
    throw new Error(
      `build loopbackhost: ${loopbackhostBuild.stdout.toString()}${loopbackhostBuild.stderr.toString()}`
    );
  }
});

// The harness: the script's shell settings, its note, fail and the helpers start_natsd and
// restart_natsd call, then natsd's first start. It prints `natsd <pid> on <address>:<port>`, stops
// natsd (stop_pid) and prints `stopped`, reads one line on stdin, which the test writes once it
// holds 127.0.0.1 at the port, runs restart_natsd and prints
// `restart <status> natsd <pid> reason <refusal>`. It waits for the test to observe native INFO
// before exiting. On any exit it stops the natsd it started last by its pid, as the script's cleanup does.
const harnessScript = `set -Eeuo pipefail
${nameMissingHelpers(script)}
root=${JSON.stringify(root)} work=$WORK evidence=$WORK/evidence timeout_hook=
check=bus-outage-keeps-claims reason=
natsd_pid= nats_address= nats_host= nats_port= nats_url=
${fn("note")}
${fn("fail")}
. ${JSON.stringify(rig)}
${["refuse", "wait_until", "log_count", "log_count_at_least", "start_natsd", "restart_natsd"].map(fn).join("\n")}
trap 'stop_pid "$natsd_pid"' EXIT
trap 'exit 143' TERM
mkdir -p "$evidence/logs"
start_natsd
printf 'natsd %s on %s\\n' "$natsd_pid" "$nats_address"
stop_pid "$natsd_pid"
natsd_pid=
echo stopped
read -r _
status=0
restart_natsd || status=$?
printf 'restart %s natsd %s reason %s\\n' "$status" "$natsd_pid" "$reason"
read -r _
`;

type Harness = {
  process: Bun.Subprocess<"pipe", "pipe", "pipe">;
  out: () => string;
  err: () => string;
  printed: (pattern: RegExp, what: string) => Promise<RegExpExecArray>;
};

function startHarness(): Harness {
  const child = Bun.spawn(["bash", "-c", harnessScript], {
    env: { PATH: process.env.PATH ?? "", WORK: dir },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  let out = "";
  let err = "";
  let drained = false;
  const read = async (stream: ReadableStream<Uint8Array>, add: (text: string) => void) => {
    const decoder = new TextDecoder();
    for await (const chunk of stream) add(decoder.decode(chunk, { stream: true }));
  };
  void Promise.all([
    child.exited,
    read(child.stdout, (text) => {
      out += text;
    }),
    read(child.stderr, (text) => {
      err += text;
    }),
  ]).then(() => {
    drained = true;
  });
  return {
    process: child,
    out: () => out,
    err: () => err,
    printed: (pattern, what) =>
      until(what, () => {
        const found = pattern.exec(out);
        if (found !== null) return found;
        if (drained) {
          throw new Error(
            `the harness exited ${child.exitCode ?? child.signalCode} before ${what}; it printed:\n${out}and on stderr:\n${err}`
          );
        }
        return false;
      }),
  };
}

let harness: Harness | undefined;
const natsdPids: number[] = [];
let claim: { host: string; owner: number } | undefined;
let holder: Server | undefined;
const held: Socket[] = [];
const reached: string[] = [];

// hold listens on 127.0.0.1:port, where another stack's server could take natsd's port while natsd
// is down, and records each connection it is given.
async function hold(port: number): Promise<Server> {
  const server = createServer((socket) => {
    reached.push(`${socket.remoteAddress}:${socket.remotePort}`);
    held.push(socket);
    socket.on("error", () => {});
    socket.write("held-listener-is-not-nats\r\n");
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(port, "127.0.0.1", listening.resolve);
  await settled(`the test's listener to hold 127.0.0.1:${port}`, listening.promise);
  return server;
}

async function nativeInfo(address: string): Promise<string> {
  const separator = address.lastIndexOf(":");
  const socket = createConnection({
    host: address.slice(0, separator),
    port: Number(address.slice(separator + 1)),
  });
  const greeting = Promise.withResolvers<string>();
  const closed = Promise.withResolvers<void>();
  let received = "";
  socket.setEncoding("utf8");
  socket.on("data", (chunk) => {
    received += chunk;
    const end = received.indexOf("\r\n");
    if (end !== -1) greeting.resolve(received.slice(0, end));
  });
  socket.on("error", greeting.reject);
  socket.once("close", () => {
    greeting.reject(new Error(`the restarted endpoint ${address} closed before INFO: ${received}`));
    closed.resolve();
  });
  try {
    return await settled(`the restarted native NATS at ${address} to send INFO`, greeting.promise);
  } finally {
    socket.destroy();
    await settled("the restarted NATS probe socket to close", closed.promise);
  }
}

// release removes the claim natsd's first start made for the harness's shell (-claim-for), and no
// other, with loopbackhost -release, as nats-host.sh's release_nats_host does: internal/testport's
// Release, which holds the claims directory's lock while it reads the claim's owner and removes it.
function release({ host, owner }: { host: string; owner: number }): void {
  const released = Bun.spawnSync([loopbackhost, "-owner", String(owner), "-release", host], {
    stdout: "pipe",
    stderr: "pipe",
  });
  if (released.exitCode !== 0) {
    throw new Error(
      `release ${owner}'s claim on ${host}: ${released.stdout.toString()}${released.stderr.toString()}`
    );
  }
}

afterEach(async () => {
  const running = harness;
  harness = undefined;
  if (running !== undefined) {
    if (running.process.exitCode === null && running.process.signalCode === null) {
      running.process.kill("SIGTERM");
    }
    await settled("the harness to exit, its EXIT trap stopping natsd", running.process.exited);
  }
  // A natsd the harness could not stop, by the pid it printed, while that pid still runs this
  // natsd.
  const stopped = natsdPids.splice(0);
  const binary = stopped.length > 0 ? realpathSync(natsd) : "";
  for (const pid of stopped) {
    let runs = "";
    try {
      runs = readlinkSync(`/proc/${pid}/exe`);
    } catch {}
    if (runs === binary) process.kill(pid, "SIGKILL");
  }
  if (claim !== undefined) release(claim);
  claim = undefined;
  for (const socket of held.splice(0)) socket.destroy();
  const server = holder;
  holder = undefined;
  if (server !== undefined) {
    const closed = Promise.withResolvers<void>();
    server.close(() => closed.resolve());
    await settled("the test's listener on 127.0.0.1 to close", closed.promise);
  }
  reached.length = 0;
});

gate.describe("restart_natsd (envoy-session-states.sh's check 2)", () => {
  test("brings natsd back ready on its own address and port while 127.0.0.1 is held at that port, and nothing reaches the holder", async () => {
    const started = startHarness();
    harness = started;
    const [, first = "", address = ""] = await started.printed(
      /^natsd (\d+) on (\S+)$/m,
      "natsd's first start to report its address"
    );
    natsdPids.push(Number(first));
    const host = address.slice(0, address.lastIndexOf(":"));
    const port = Number(address.slice(address.lastIndexOf(":") + 1));
    claim = { host, owner: started.process.pid };
    expect(
      host,
      `natsd's first start listens on ${address}: its claimed address is never 127.0.0.1 on Linux`
    ).not.toBe("127.0.0.1");
    await started.printed(/^stopped$/m, "the harness to stop natsd");
    const atStop = readFileSync(log).length;
    holder = await hold(port);
    started.process.stdin.write("held\n");
    await started.process.stdin.flush();
    const [, status = "", restarted = "", reason = ""] = await started.printed(
      /^restart (\d+) natsd (\d*) reason (.*)$/m,
      "restart_natsd to return"
    );
    if (restarted !== "") natsdPids.push(Number(restarted));
    expectNoMissingHelpers(started.out(), started.err());
    const logged = readFileSync(log);
    expect(
      status,
      `natsd was not ready again after restart_natsd on ${address} with 127.0.0.1:${port} held ` +
        `(status ${status}): ${reason}; natsd's log since the stop:\n${logged.subarray(atStop)}`
    ).toBe("0");
    const clients = [
      ...logged.toString().matchAll(/Listening for client connections on (\S+)/g),
    ].map((line) => line[1]);
    expect(
      clients,
      "natsd's log names the client address of its first start, then of its restart"
    ).toEqual([address, address]);
    const endpoint = clients[1];
    if (endpoint === undefined) throw new Error("the restarted natsd logged no client endpoint");
    const greeting = await nativeInfo(endpoint);
    expect(greeting, `the actual restarted endpoint ${endpoint} greets a client`).toStartWith(
      "INFO "
    );
    const info = JSON.parse(greeting.slice("INFO ".length)) as { server_id?: unknown };
    expect(typeof info.server_id, `the native INFO contains its server_id: ${greeting}`).toBe(
      "string"
    );
    expect(info.server_id, "the restarted native NATS has a nonempty server_id").not.toBe("");
    expect(reached, `the listener holding 127.0.0.1:${port} through the restart`).toEqual([]);
    started.process.stdin.write("observed INFO\n");
    await started.process.stdin.flush();
    await settled("the harness to exit", started.process.exited);
    expect(started.err(), "the harness's stderr").toBe("");
    expect(started.process.exitCode, `the harness's exit; it printed:\n${started.out()}`).toBe(0);
  });
});
