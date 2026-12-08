import { afterEach, beforeAll, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdirSync, readFileSync, readlinkSync, realpathSync, writeFileSync } from "node:fs";
import { get } from "node:http";
import { createConnection } from "node:net";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect, Events, type NatsConnection, type QueuedIterator, type Status } from "nats";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

const root = join(import.meta.dir, "..", "..", "..");
const envoy = join(root, "packages", "envoy");
const script = join(import.meta.dir, "live-daemon-proof.sh");
const fn = scriptFunctions(script);
const bash = hostTool("bash");
const go = hostTool("go");
const gate = hostGate({
  programs: ["bash", "go", "awk", "grep", "seq"],
  reason:
    process.platform === "linux"
      ? ""
      : "This row needs Linux's distinct claimed loopback addresses and /proc process identities.",
});
const dir = temporaryDirectory("live-daemon-proof-broker");
const bin = join(dir, "bin");
const native = join(bin, "nats-server");
const wrapper = join(bin, "nats-server-forced");
let goroot = "";
let goCache = "";
let goModCache = "";

// Keep the real claim library separate from the broker harness: its builder and release
// run in the owner shells, not in the stock native server installer.
const claimSetup = `. ${JSON.stringify(join(envoy, "scripts", "lib", "nats-host.sh"))}`;
const claimCleanup = "release_nats_host";

function environment(): Record<string, string> {
  if (go === null) throw new Error("the host gate requires go");
  return {
    PATH: `${goroot === "" ? dirname(go) : join(goroot, "bin")}:${process.env.PATH ?? ""}`,
    HOME: join(dir, "home"),
    TMPDIR: join(dir, "tmp"),
    GOPATH: join(dir, "go-path"),
    GOCACHE: goCache,
    GOMODCACHE: goModCache,
    XDG_CACHE_HOME: join(dir, "cache"),
    XDG_CONFIG_HOME: join(dir, "config"),
    ...(goroot === "" ? {} : { GOROOT: goroot }),
  };
}

beforeAll(() => {
  if (gate.missing) return;
  if (go === null) throw new Error("the host gate requires go");
  for (const name of ["bin", "home", "tmp"]) mkdirSync(join(dir, name));
  const module = readFileSync(join(envoy, "go.mod"), "utf8");
  const version = /^\s*github\.com\/nats-io\/nats-server\/v2\s+(v\S+)\s*$/m.exec(module)?.[1];
  if (version === undefined) throw new Error("go.mod pins no stock nats-server version");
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
  // As require_nats_server does, bypass mise's GOBIN rewrite with the selected toolchain's go.
  const selected = Bun.spawnSync([go, "env", "GOROOT"], {
    cwd: envoy,
    env: environment(),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (selected.exitCode !== 0) {
    throw new Error(`go env GOROOT: ${selected.stdout.toString()}${selected.stderr.toString()}`);
  }
  goroot = selected.stdout.toString().trim();
  if (goroot === "") throw new Error("go env GOROOT returned no toolchain");
  const installed = Bun.spawnSync(
    [join(goroot, "bin", "go"), "install", `github.com/nats-io/nats-server/v2@${version}`],
    {
      cwd: dir,
      env: { ...environment(), GOBIN: bin },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  if (installed.exitCode !== 0) {
    throw new Error(
      `install stock nats-server ${version}: ${installed.stdout.toString()}${installed.stderr.toString()}`
    );
  }
  writeFileSync(
    wrapper,
    `#!/usr/bin/env bash
set -u
server=\${NATIVE_NATS_SERVER:-}
[[ -x $server ]] || { echo "nats-server-forced: no executable at '$server'" >&2; exit 127; }
args=()
forced=no
while (($#)); do
  if [[ $1 == -p && $# -ge 2 && -n \${BROKER_FORCED_PORT:-} ]]; then
    args+=(-p "$BROKER_FORCED_PORT")
    forced=yes
    shift 2
    continue
  fi
  args+=("$1")
  shift
done
if [[ -n \${BROKER_FORCED_PORT:-} && $forced != yes ]]; then
  echo "nats-server-forced: the launch line gives no -p, so its port cannot be forced onto $BROKER_FORCED_PORT" >&2
  exit 126
fi
args+=(-m -1)
echo "nats-server-forced: $server \${args[*]}\${BROKER_FORCED_PORT:+ (port forced onto $BROKER_FORCED_PORT)}" >&2
exec "$server" "\${args[@]}"
`,
    { mode: 0o755 }
  );
});

// Each shell is the sole owner of its child server and its real address claim. A stays alive
// between stop and restart; both launches use the same helper, work directory and store.
const harnessScript = `set -Eeuo pipefail
${nameMissingHelpers(script)}
work=$WORK evidence=$WORK/first nats_bin=$BROKER_WRAPPER
nats_pid= port_nats= nats_host= nats_host_bin= check=broker
${claimSetup}
${["note", "fail", "start_nats_broker"].map(fn).join("\n")}
stop_broker() {
  if [ -n "$nats_pid" ]; then
    kill -TERM "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
    nats_pid=
  fi
}
finish() {
  local status=$?
  trap - EXIT
  stop_broker
  ${claimCleanup}
  exit "$status"
}
report() {
  printf '%s\\t%s\\t%s\\t%s\\t%s\\t%s\\n' "$1" "$nats_pid" "$$" "$nats_host" "$nats_host_bin" "$port_nats"
}
trap finish EXIT
trap 'exit 143' TERM INT HUP
mkdir -p "$evidence" "$WORK/restart"
start_nats_broker
report started
read -r _ || exit 0
if [ "$STACK" = A ]; then
  stop_broker
  echo stopped
  read -r _ || exit 0
  export BROKER_FORCED_PORT=$port_nats
  evidence=$WORK/restart
  echo restarting
  start_nats_broker
  report restarted
  read -r _ || exit 0
fi
`;

type State = { pid: number; owner: number; host: string; claimBinary: string; port: string };
type Reports = { address: string; monitor: string };
type Stack = {
  child: Bun.Subprocess<"pipe", "pipe", "pipe">;
  work: string;
  out: () => string;
  err: () => string;
  done: Promise<number>;
  printed: (pattern: RegExp, what: string) => Promise<RegExpExecArray>;
};
const stacks: Stack[] = [];
let client: NatsConnection | undefined;
let clientConnecting: Promise<NatsConnection> | undefined;
let statusReader: QueuedIterator<Status> | undefined;
let statusesDone: Promise<void> | undefined;
const statuses: { type: string; serverId: string | undefined }[] = [];

function startStack(name: "A" | "B", forcedPort = ""): Stack {
  if (bash === null) throw new Error("the host gate requires bash");
  const work = join(dir, name);
  mkdirSync(work);
  const child = Bun.spawn([bash, "-c", harnessScript], {
    cwd: root,
    env: {
      ...environment(),
      WORK: work,
      STACK: name,
      BROKER_WRAPPER: wrapper,
      NATIVE_NATS_SERVER: native,
      BROKER_FORCED_PORT: forcedPort,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  let out = "";
  let err = "";
  let drained = false;
  const read = async (stream: ReadableStream<Uint8Array>, append: (text: string) => void) => {
    const decoder = new TextDecoder();
    for await (const chunk of stream) append(decoder.decode(chunk, { stream: true }));
    append(decoder.decode());
  };
  const done = Promise.allSettled([
    child.exited,
    read(child.stdout, (text) => {
      out += text;
    }),
    read(child.stderr, (text) => {
      err += text;
    }),
  ]).then(([exited, stdout, stderr]) => {
    drained = true;
    const errors = [exited, stdout, stderr].flatMap((result) =>
      result.status === "rejected" ? [result.reason] : []
    );
    if (errors.length > 1) {
      throw new AggregateError(errors, "the owner shell and its output drains failed", {
        cause: errors[0],
      });
    }
    if (exited.status === "rejected") throw exited.reason;
    if (stdout.status === "rejected") throw stdout.reason;
    if (stderr.status === "rejected") throw stderr.reason;
    return exited.value;
  });
  const stack: Stack = {
    child,
    work,
    done,
    out: () => out,
    err: () => err,
    printed: (pattern, what) =>
      until(what, () => {
        const found = pattern.exec(out);
        if (found !== null) return found;
        if (drained) {
          throw new Error(
            `unknown native broker result: ${what}; shell exited ${child.exitCode}:\n${out}${err}`
          );
        }
        return false;
      }),
  };
  stacks.push(stack);
  return stack;
}

async function send(stack: Stack, command: string): Promise<void> {
  stack.child.stdin.write(`${command}\n`);
  await settled(
    `stack ${stack.work} to receive ${command}`,
    Promise.resolve(stack.child.stdin.flush())
  );
}

function state(output: string, label: string): State | undefined {
  const found = new RegExp(
    `^${label}\\t(\\d+)\\t(\\d+)\\t([^\\t\\n]*)\\t([^\\t\\n]*)\\t(\\d+)\\n`,
    "m"
  ).exec(output);
  if (found === null) return undefined;
  return {
    pid: Number(found[1]),
    owner: Number(found[2]),
    host: found[3] ?? "",
    claimBinary: found[4] ?? "",
    port: found[5] ?? "",
  };
}

function reports(log: string): Reports {
  const address = /Listening for client connections on (\S+)/.exec(log)?.[1];
  const monitor = /Starting http monitor on (\S+)/.exec(log)?.[1];
  if (address === undefined || monitor === undefined) {
    throw new Error(
      `unknown native broker result: missing native client or monitor report:\n${log}`
    );
  }
  return { address, monitor };
}

function endpoint(address: string): { host: string; port: string } {
  const separator = address.lastIndexOf(":");
  return { host: address.slice(0, separator), port: address.slice(separator + 1) };
}

function requireNativeServer(
  stack: Stack,
  started: State,
  address: string,
  requestedPort: string
): void {
  const args = readFileSync(`/proc/${started.pid}/cmdline`, "utf8").split("\0").slice(0, -1);
  const expected = [
    native,
    "-js",
    "-a",
    endpoint(address).host,
    "-p",
    requestedPort,
    "-sd",
    join(stack.work, "nats-store"),
    "-m",
    "-1",
  ];
  if (
    readlinkSync(`/proc/${started.pid}/exe`) !== realpathSync(native) ||
    JSON.stringify(args) !== JSON.stringify(expected)
  ) {
    throw new Error(
      `unknown native broker result: pid ${started.pid} did not exec the stock server with ${JSON.stringify(expected)}; argv ${JSON.stringify(args)}`
    );
  }
}

type NativeConnection = { cid: number; kind: string; name?: string; stop?: string };
type Connz = { server_id: string; total: number; connections: NativeConnection[] | null };
type Varz = { server_id: string; total_connections: number };

// No pooled HTTP socket survives a read. A native HTTP error is a failure, not an empty listing.
async function monitor<T>(address: string, path: string): Promise<T> {
  const answer = Promise.withResolvers<T>();
  const closed = Promise.withResolvers<void>();
  const url = `http://${address}${path}`;
  const request = get(url, { agent: false }, (response) => {
    let body = "";
    response.setEncoding("utf8");
    response.on("data", (chunk: string) => {
      body += chunk;
    });
    response.on("error", answer.reject);
    response.on("aborted", () => answer.reject(new Error(`${url}: response aborted`)));
    response.on("end", () => {
      if (response.statusCode !== 200) {
        answer.reject(new Error(`${url}: HTTP ${response.statusCode}: ${body}`));
        return;
      }
      try {
        answer.resolve(JSON.parse(body) as T);
      } catch (error) {
        answer.reject(error);
      }
    });
  });
  request.on("error", answer.reject);
  request.once("close", closed.resolve);
  try {
    return await settled(`native ${url} to answer`, answer.promise);
  } finally {
    request.destroy();
    await settled(`native ${url}'s socket to close`, closed.promise);
  }
}

async function variables(address: string): Promise<Varz> {
  const report = await monitor<Varz>(address, "/varz");
  if (
    typeof report.server_id !== "string" ||
    report.server_id === "" ||
    !Number.isSafeInteger(report.total_connections) ||
    report.total_connections < 0
  ) {
    throw new Error(
      `unknown native broker result: incomplete native /varz: ${JSON.stringify(report)}`
    );
  }
  return report;
}

function connections(report: Connz): NativeConnection[] {
  if (Array.isArray(report.connections)) return report.connections;
  if (report.connections === null && report.total === 0) return [];
  throw new Error(
    `unknown native broker result: missing native connections report: ${JSON.stringify(report)}`
  );
}

async function namedOn(address: string, name: string, serverId: string): Promise<boolean> {
  const report = await monitor<Connz>(address, "/connz?limit=2147483647");
  if (report.server_id !== serverId) {
    throw new Error(`native /connz changed server identity at ${address}`);
  }
  return connections(report).some(
    (connection) =>
      connection.kind === "Client" && connection.name === name && connection.stop === undefined
  );
}

type History = {
  connections: NativeConnection[];
  totalBefore: number;
  totalAfter: number;
};

// The HTTP equivalent of testnats.Server.Connections: account for every accepted Client CID
// exactly once, including a just-closed INFO probe, with an unchanged total around the listing.
async function history(address: string, serverId: string): Promise<History> {
  return until(
    "B's open-and-closed client history to account for every accepted CID once",
    async () => {
      const before = await variables(address);
      const report = await monitor<Connz>(address, "/connz?state=all&limit=2147483647");
      const after = await variables(address);
      if ([before.server_id, report.server_id, after.server_id].some((id) => id !== serverId)) {
        throw new Error(`native history changed server identity at ${address}`);
      }
      const listed = connections(report).filter((connection) => connection.kind === "Client");
      const ids = new Set(listed.map((connection) => connection.cid));
      if (listed.some((connection) => !Number.isSafeInteger(connection.cid))) {
        throw new Error(`native /connz has no client CID: ${JSON.stringify(report)}`);
      }
      if (
        ids.size !== listed.length ||
        ids.size !== before.total_connections ||
        after.total_connections !== before.total_connections
      ) {
        return false;
      }
      return {
        connections: listed,
        totalBefore: before.total_connections,
        totalAfter: after.total_connections,
      };
    }
  );
}

// Refusal is an immediate endpoint observation, never an elapsed-absence isolation proof.
// If the old endpoint answers while A is stopped, its native INFO must identify B.
async function nativeInfo(address: string): Promise<string | undefined> {
  const { host, port } = endpoint(address);
  const socket = createConnection({ host, port: Number(port) });
  const answer = Promise.withResolvers<string | undefined>();
  const closed = Promise.withResolvers<void>();
  let received = "";
  socket.setEncoding("utf8");
  socket.on("data", (chunk) => {
    received += chunk;
    const end = received.indexOf("\r\n");
    if (end === -1) return;
    try {
      if (!received.startsWith("INFO ")) {
        throw new Error(`not native INFO at ${address}: ${received}`);
      }
      const info = JSON.parse(received.slice(5, end)) as { server_id?: unknown };
      if (typeof info.server_id !== "string" || info.server_id === "") {
        throw new Error(`missing native server_id at ${address}: ${received}`);
      }
      answer.resolve(info.server_id);
    } catch (error) {
      answer.reject(error);
    }
  });
  socket.on("error", (error: NodeJS.ErrnoException) => {
    if (error.code === "ECONNREFUSED") answer.resolve(undefined);
    else answer.reject(error);
  });
  socket.once("close", () => {
    answer.reject(new Error(`native endpoint ${address} closed before INFO: ${received}`));
    closed.resolve();
  });
  try {
    return await settled(
      `the controlled old endpoint ${address} to answer INFO or refuse`,
      answer.promise
    );
  } finally {
    socket.destroy();
    await settled("the native INFO probe socket to close", closed.promise);
  }
}

afterEach(async () => {
  const errors: unknown[] = [];
  let connected = client;
  try {
    connected ??= await clientConnecting;
  } catch (error) {
    errors.push(error);
  }
  try {
    if (connected !== undefined) {
      try {
        await settled("the real reconnecting NATS client to close", connected.close());
      } catch (error) {
        errors.push(error);
      }
      try {
        await settled("the real reconnecting NATS client's closed report", connected.closed());
      } catch (error) {
        errors.push(error);
      }
    }
  } finally {
    // nats.js leaves status readers waiting after close; stop the queue the row iterates.
    try {
      statusReader?.stop();
    } catch (error) {
      errors.push(error);
    }
  }
  try {
    if (statusesDone !== undefined) {
      await settled("the client's status reader to finish", statusesDone);
    }
  } catch (error) {
    errors.push(error);
  }
  client = undefined;
  clientConnecting = undefined;
  statusReader = undefined;
  statusesDone = undefined;
  statuses.length = 0;
  // EOF ends either shell's current command phase. Only that shell stops/reaps its server
  // and releases its claim; done also waits for both output streams to drain.
  await Promise.all(
    stacks.splice(0).map(async (stack) => {
      try {
        await settled(
          "the owner shell's command input to close",
          Promise.resolve(stack.child.stdin.end())
        );
      } catch (error) {
        errors.push(error);
      }
      try {
        await settled(
          "the owner shell to stop/reap its broker, release its claim and exit",
          stack.done
        );
      } catch (error) {
        errors.push(error);
      }
    })
  );
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) {
    throw new AggregateError(errors, "the native broker's owned cleanup failed", {
      cause: errors[0],
    });
  }
});

gate.test(
  "a restarted native broker keeps its reconnecting client from a second stack",
  async () => {
    const a = startStack("A");
    await a.printed(/^started\t[^\n]*\n/m, "A's original broker start");
    const first = state(a.out(), "started");
    if (first === undefined) {
      throw new Error(`unknown native broker result: A has no startup state: ${a.out()}`);
    }
    const original = reports(readFileSync(join(a.work, "first", "nats.log"), "utf8"));
    requireNativeServer(a, first, original.address, "-1");
    const aVarz = await variables(original.monitor);
    const name = `native-broker-client-${randomUUID()}`;
    clientConnecting = connect({
      servers: [`nats://${original.address}`],
      name,
      reconnect: true,
      maxReconnectAttempts: -1,
      reconnectTimeWait: 50,
      reconnectJitter: 0,
    });
    client = await settled("the real JavaScript NATS client to connect to A", clientConnecting);
    const nc = client;
    const reader = nc.status() as QueuedIterator<Status>;
    statusReader = reader;
    statusesDone = (async () => {
      for await (const status of reader) {
        statuses.push({ type: status.type, serverId: nc.info?.server_id });
      }
    })();
    await until("A's actual /connz to name its connected client", () =>
      namedOn(original.monitor, name, aVarz.server_id)
    );
    await send(a, "stop");
    await a.printed(/^stopped\n/m, "A's shell to reap its server while retaining its claim");
    await until("the real NATS client to observe A's disconnect", () =>
      statuses.some((status) => status.type === Events.Disconnect)
    );

    const b = startStack("B", endpoint(original.address).port);
    await b.printed(/^started\t[^\n]*\n/m, "B's forced native broker start");
    const second = state(b.out(), "started");
    if (second === undefined) {
      throw new Error(`unknown native broker result: B has no startup state: ${b.out()}`);
    }
    const other = reports(readFileSync(join(b.work, "first", "nats.log"), "utf8"));
    if (endpoint(other.address).port !== endpoint(original.address).port) {
      throw new Error(
        `unknown native broker result: B did not take A's port: ${other.address}, was ${original.address}`
      );
    }
    requireNativeServer(b, second, other.address, endpoint(original.address).port);
    const bVarz = await variables(other.monitor);
    const atOldEndpoint = await nativeInfo(original.address);
    if (atOldEndpoint !== undefined) {
      if (atOldEndpoint !== bVarz.server_id) {
        throw new Error("unknown native broker result: the old endpoint answered, but was not B");
      }
      await until("B's actual /connz to name A's real reconnecting client", () =>
        namedOn(other.monitor, name, bVarz.server_id)
      );
    }

    await send(a, "restart");
    await a.printed(/^restarting\n/m, "A's original owner shell to attempt the restart");
    const restarted = await until(
      "A's restart to report success or its owner shell to exit",
      () => {
        const running = state(a.out(), "restarted");
        if (running !== undefined) return { status: 0, running };
        if (a.child.exitCode !== null || a.child.signalCode !== null) {
          return { status: a.child.exitCode ?? 128, running: undefined };
        }
        return false;
      }
    );
    if (restarted.status !== 0) await settled("A's failed restart output to drain", a.done);
    // Capture both before any behavior assertion, including when the restart fails.
    const restartStatus = restarted.status;
    const restartLog = readFileSync(join(a.work, "restart", "nats.log"), "utf8");
    expectNoMissingHelpers(a.out(), a.err(), b.out(), b.err());
    const bindRefused = restartStatus !== 0 && restartLog.includes("bind: address already in use");
    if (restartStatus !== 0 && !(atOldEndpoint === bVarz.server_id && bindRefused)) {
      throw new Error(
        `unknown native broker result: A's restart exited ${restartStatus}, not the observed B-capture plus bind refusal:\n${restartLog}\n${a.err()}`
      );
    }
    let back: Reports | undefined;
    let restartedServerId: string | undefined;
    let reconnected = false;
    if (restartStatus === 0) {
      back = reports(restartLog);
      const restartedId = (await variables(back.monitor)).server_id;
      restartedServerId = restartedId;
      const restartedMonitor = back.monitor;
      await until(
        "A's restarted native /connz to name its real reconnected client",
        async () =>
          (await namedOn(restartedMonitor, name, restartedId)) &&
          statuses.some(
            (status) => status.type === Events.Reconnect && status.serverId === restartedId
          )
      );
      reconnected = true;
    }
    const bHistory = await history(other.monitor, bVarz.server_id);
    const captured = bHistory.connections.filter((connection) => connection.name === name);
    console.log(
      `native-broker-observation ${JSON.stringify({
        clientName: name,
        original: {
          address: original.address,
          serverId: aVarz.server_id,
          state: first,
          clientObserved: true,
        },
        other: {
          address: other.address,
          serverId: bVarz.server_id,
          state: second,
          history: bHistory.connections,
          historyTotalBefore: bHistory.totalBefore,
          historyTotalAfter: bHistory.totalAfter,
        },
        oldEndpointServerId: atOldEndpoint ?? null,
        restart: {
          status: restartStatus,
          log: restartLog,
          address: back?.address ?? null,
          state: restarted.running ?? null,
          serverId: restartedServerId ?? null,
          clientObserved: reconnected,
          reconnected,
        },
      })}`
    );
    const classFailure = captured.length > 0 && bindRefused;
    expect(
      classFailure,
      `native broker class failure: B captured ${name} ${captured.length} time(s), and A's restart exited ${restartStatus}; original ${original.address}, B ${other.address}; restart log:\n${restartLog}`
    ).toBe(false);

    // Check claim ownership only after rejecting the combined native class failure.
    expect(restartStatus, `A's restart log:\n${restartLog}`).toBe(0);
    expect(back?.address, "A restarted at its exact original address and port").toBe(
      original.address
    );
    expect(first.host, "A's helper state exposes its actual claimed host").toBe(
      endpoint(original.address).host
    );
    expect(first.host, "A holds a distinct Linux loopback address").not.toBe("127.0.0.1");
    expect(first.owner, "A's real owner shell holds the claim").toBe(a.child.pid);
    expect(first.claimBinary, "A built the real claim helper in its own work directory").toBe(
      join(a.work, "bin", "loopbackhost")
    );
    expect(second.host, "B's helper state exposes its actual claimed host").toBe(
      endpoint(other.address).host
    );
    expect(
      second.host,
      "A's living owner shell keeps its claim while its server is stopped"
    ).not.toBe(first.host);
    expect(restarted.running?.owner, "A's same shell owns both starts").toBe(first.owner);
    expect(
      restarted.running?.host,
      "A reuses its original claim instead of acquiring another"
    ).toBe(first.host);
    expect(restarted.running?.claimBinary, "A keeps the original real claim helper").toBe(
      first.claimBinary
    );
    expect(restarted.running?.port, "A exposes the original port to the driver").toBe(first.port);
    if (restarted.running === undefined || back === undefined) {
      throw new Error("A reported no successful restart");
    }
    requireNativeServer(a, restarted.running, back.address, endpoint(original.address).port);
    expect(captured, "B's settled open-and-closed history never names A's client").toEqual([]);
  }
);
