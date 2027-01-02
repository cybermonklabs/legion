import assert from "node:assert/strict";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  openSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createConnection, createServer, type Socket } from "node:net";
import { dirname, join } from "node:path";
import type { Json } from "./host-records-runtime";

const launch = JSON.parse(process.env.HOST_RECORDS_LAUNCH_JSON ?? "null") as Json | null;
assert(
  launch && typeof launch.session === "string",
  "HOST_RECORDS_LAUNCH_JSON must name an actual omp launch"
);
const { session, run, root, omp, pin, natives, plugin } = launch;
for (const directory of [
  root,
  `${root}/home`,
  `${root}/agent`,
  `${root}/cwd`,
  `${root}/sessions`,
  `${root}/tmp`,
  `${root}/proof`,
])
  mkdirSync(directory, { recursive: true, mode: 0o700 });
for (const [name, content] of Object.entries<string>(launch.files)) {
  mkdirSync(dirname(join(root, name)), { recursive: true, mode: 0o700 });
  writeFileSync(join(root, name), content, { mode: 0o600 });
}
const home = {
  PATH: process.env.PATH,
  HOME: `${root}/home`,
  TMPDIR: `${root}/tmp`,
  PI_NATIVES_DIR: natives,
};
const version = Bun.spawnSync([omp, "--version"], { env: home });
const reported = new TextDecoder().decode(version.stdout).trim();
if (
  version.exitCode !== 0 ||
  (pin !== undefined &&
    !reported.split(/[\s/@]+/).some((word) => word.replace(/^v/, "").split("-")[0] === pin))
)
  throw new Error(`The omp executable is not the pinned release ${pin}: ${reported}`);

const bundle = readFileSync(plugin, "utf8");
const operations = [
  "read",
  "findRow",
  "confirmRow",
  "append",
  "after-confirmRow",
  "after-append",
  "before-hand",
  "before-spawn",
];
const proofControls = bundle.includes("LEGION_HOST_RECORDS_PROOF_DIR")
  ? operations.filter((name) => new RegExp(`["'\`]${name}["'\`]`).test(bundle))
  : [];

const upstream = new URL(launch.nats);
const sockets = new Set<Socket>();
let online = true;
const gate = createServer((downstream) => {
  if (!online) {
    downstream.destroy();
    return;
  }
  const server = createConnection({ host: upstream.hostname, port: Number(upstream.port) });
  downstream.pipe(server);
  server.pipe(downstream);
  for (const socket of [downstream, server]) {
    sockets.add(socket);
    socket.on("error", () => {
      downstream.destroy();
      server.destroy();
    });
    socket.on("close", () => {
      sockets.delete(socket);
      downstream.destroy();
      server.destroy();
    });
  }
});
const listening = Promise.withResolvers<void>();
gate.once("error", listening.reject);
gate.listen(0, "127.0.0.1", () => listening.resolve());
await listening.promise;
const address = gate.address();
assert(address && typeof address !== "string");
writeFileSync(
  `${root}/agent/envoy.json`,
  JSON.stringify({
    envoy: { enabled: true, url: launch.listener, natsUrls: [`nats://127.0.0.1:${address.port}`], ...launch.envoyFile },
    dispatch: { enabled: true, serverUrl: launch.dispatch, token: launch.agentToken },
  }),
  { mode: 0o600 }
);

const argv = [
  omp,
  ...(launch.inATerminal === true ? [] : launch.print === undefined ? ["--mode", "rpc"] : ["--print"]),
  ...(launch.inATerminal === true || launch.print !== undefined || launch.envoyFile?.natsAuth === "broker" ? [] : ["--no-ui"]),
  "--model",
  "anthropic/claude-haiku-4-5",
  "--thinking",
  "off",
  "--cwd",
  `${root}/cwd`,
  "--session-dir",
  `${root}/sessions`,
  "--no-extensions",
  "--no-rules",
  "--no-lsp",
  "--no-title",
  ...(launch.skills ? [] : ["--no-skills"]),
  "--tools",
  ["envoy_subscribe", "envoy_role_set", ...launch.tools].join(","),
  ...[...launch.extensionsBefore, plugin, ...(launch.extensionsAfter ?? [])].flatMap((path: string) => ["--extension", path]),
  ...(launch.resume ? ["--resume", session, "--resume-in-cwd"] : ["--session-id", session]),
  "--append-system-prompt",
  "This is an isolated functional proof. Reply with HOST-RECORDS-MODEL-ACK. Use a named Envoy tool only when requested.",
  ...(launch.print === undefined ? [] : [launch.print]),
];
const env: NodeJS.ProcessEnv = {
  ...home,
  LANG: "C.UTF-8",
  PI_CODING_AGENT_DIR: `${root}/agent`,
  ENVOY_CONFIG_FILE: `${root}/agent/envoy.json`,
  OMP_SESSION_EXCLUSIVE: "1",
  OMP_SESSION_STORAGE: launch.storage,
  ...(launch.storage === "sql"
    ? { OMP_SESSION_SQL_DSN_FILE: launch.dsnFile, OMP_SESSION_SQL_CREATE_TABLE: "1" }
    : {}),
  ANTHROPIC_BASE_URL: launch.model,
  ANTHROPIC_API_KEY: "host-records-scripted-model-no-credential",
  ENVOY_HEARTBEAT_MS: "1000",
  LEGION_HOST_RECORDS_PROOF_DIR: `${root}/proof`,
  HOST_RECORDS_RUN: run,
  ...launch.environment,
};
const raw = `${root}/host-output.log`;
if (launch.inATerminal === true) {
  let seen = "";
  const decoder = new TextDecoder();
  const tty = new Bun.Terminal({
    cols: 140,
    rows: 45,
    data(_terminal, bytes) {
      seen = `${seen}${decoder.decode(bytes, { stream: true })}`.slice(-400_000);
    },
  });
  const typed = Bun.spawn(["/bin/sh", "-c", 'exec "$@" 2>>"$0"', `${root}/host-stderr.log`, ...argv], { cwd: `${root}/cwd`, env: { ...env, TERM: "xterm-256color", OMP_SKIP_SETUP: "1" }, terminal: tty });
  const shown = (): string => seen.replace(new RegExp(`${String.fromCharCode(27)}(?:\\[[0-9;?<>=]*[ -/]*[@-~]|\\][^${String.fromCharCode(7)}]*?(?:${String.fromCharCode(7)}|${String.fromCharCode(27)}\\\\)|[@-Z_])`, "g"), "");
  const person = Bun.serve({
    hostname: launch.bind,
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      if (request.headers.get("x-host-records-run") !== run) return new Response(null, { status: 403 });
      const url = new URL(request.url);
      if (url.pathname === "/state") return Response.json({ pid: typed.pid, wrapperPid: process.pid, exited: typed.exitCode, session, screen: shown().slice(-4_000) });
      if (url.pathname === "/files") {
        const name = url.searchParams.get("name") ?? "";
        if (name === "output") return new Response(shown());
        const path = name === "events" ? `${root}/proof/events.jsonl` : `${root}/host-stderr.log`;
        return existsSync(path) ? new Response(Bun.file(path)) : new Response(null, { status: 404 });
      }
      if (url.pathname === "/type") {
        tty.write(String(((await request.json()) as Json).text));
        return Response.json({ typed: true });
      }
      return new Response("Unknown proof operation", { status: 404 });
    },
  });
  console.log(JSON.stringify({ ready: true, pid: typed.pid, port: person.port, session, omp: reported, proofControls }));
  for (const signal of ["SIGTERM", "SIGINT"] as const) process.on(signal, () => typed.kill("SIGKILL"));
  await typed.exited;
  writeFileSync(`${root}/terminal.log`, shown(), { mode: 0o600 });
  console.log(JSON.stringify({ exited: typed.exitCode, signal: typed.signalCode }));
  process.exit(0);
}
if (launch.print !== undefined) {
  const startedAt = Date.now();
  const printed = Bun.spawn(argv, { cwd: `${root}/cwd`, env, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [out, err] = await Promise.all([new Response(printed.stdout).text(), new Response(printed.stderr).text()]);
  await printed.exited;
  console.log(JSON.stringify({ printed: true, startedAt, endedAt: Date.now(), exited: printed.exitCode, signal: printed.signalCode, out, err }));
  process.exit(0);
}
const child = Bun.spawn(argv, {
  cwd: `${root}/cwd`,
  env,
  stdin: "pipe",
  stdout: "pipe",
  stderr: openSync(`${root}/host-stderr.log`, "a", 0o600),
});

const pending = new Map<string, ReturnType<typeof Promise.withResolvers<Json>>>();
const ready = Promise.withResolvers<void>();
let parts: Json[] = [];
function receive(row: Json): void {
  if (row.type === "rpc_chunk") {
    assert.equal(row.index, parts.length, "omp interleaved a chunked frame");
    parts.push(row);
    if (parts.length < row.count) return;
    const whole = Buffer.concat(parts.map((part) => Buffer.from(part.data, "base64")));
    parts = [];
    assert.equal(whole.byteLength, row.byteLength);
    receive(JSON.parse(whole.toString("utf8")));
    return;
  }
  if (row.type === "ready") ready.resolve();
  if (row.type === "response") pending.get(row.id)?.resolve(row);
}
const reading = (async () => {
  const decoder = new TextDecoder();
  let rest = "";
  for await (const bytes of child.stdout) {
    appendFileSync(raw, bytes, { mode: 0o600 });
    rest += decoder.decode(bytes, { stream: true });
    for (let end = rest.indexOf("\n"); end >= 0; end = rest.indexOf("\n")) {
      const line = rest.slice(0, end);
      rest = rest.slice(end + 1);
      if (line.startsWith("{")) receive(JSON.parse(line));
    }
  }
})();
async function rpc(command: Json): Promise<Json> {
  const id = crypto.randomUUID();
  const answer = Promise.withResolvers<Json>();
  pending.set(id, answer);
  child.stdin.write(`${JSON.stringify({ ...command, id })}\n`);
  child.stdin.flush();
  const waitsMs = command.type === "new_session" ? 300_000 : 80_000;
  const timer = setTimeout(
    () => answer.reject(new Error(`omp did not answer ${command.type} in ${waitsMs / 1_000} seconds`)),
    waitsMs
  );
  try {
    return await answer.promise;
  } finally {
    clearTimeout(timer);
    pending.delete(id);
  }
}
const early = child.exited.then((status) => {
  throw new Error(`omp exited ${status} before it was ready; see ${root}/host-stderr.log`);
});
early.catch(() => undefined);
await Promise.race([ready.promise, early]);
assert.equal((await rpc({ type: "negotiate_protocol", protocolVersion: 2 })).success, true);

const server = Bun.serve({
  hostname: launch.bind,
  port: launch.controlPort,
  idleTimeout: 0,
  async fetch(request) {
    if (request.headers.get("x-host-records-run") !== run)
      return new Response(null, { status: 403 });
    const url = new URL(request.url);
    if (request.method === "GET" && url.pathname === "/state") {
      const { data } = await rpc({ type: "get_state" });
      return Response.json({
        pid: child.pid,
        wrapperPid: process.pid,
        exited: child.exitCode,
        session: data.sessionId,
        transcript: data.sessionFile,
        streaming: data.isStreaming,
        settled: data.isSettled,
        queued: data.queuedMessageCount,
        omp: reported,
        proofControls,
        online,
      });
    }
    if (request.method === "GET" && url.pathname === "/files") {
      const allowed: Record<string, string> = {
        events: `${root}/proof/events.jsonl`,
        output: raw,
        stderr: `${root}/host-stderr.log`,
      };
      const path = allowed[url.searchParams.get("name") ?? ""];
      if (path === undefined) return new Response("Unknown evidence file", { status: 400 });
      return existsSync(path) ? new Response(Bun.file(path)) : new Response(null, { status: 404 });
    }
    if (request.method !== "POST") return new Response("Unknown proof operation", { status: 404 });
    const body = (await request.json()) as Json;
    switch (url.pathname) {
      case "/prompt": {
        if (typeof body.content !== "string")
          return new Response("content must be text", { status: 400 });
        const answer = await rpc({
          type: "prompt",
          message: body.content,
          streamingBehavior: "followUp",
        });
        return Response.json(answer, { status: answer.success ? 200 : 409 });
      }
      case "/rpc":
        return Response.json(await rpc(body));
      case "/control":
        writeFileSync(`${root}/proof/control.json`, JSON.stringify(body));
        return Response.json({ written: true });
      case "/clear-control":
        rmSync(`${root}/proof/control.json`, { force: true });
        return Response.json({ cleared: true });
      case "/nats": {
        if (typeof body.online !== "boolean")
          return new Response("online must be true or false", { status: 400 });
        online = body.online;
        if (!online) for (const socket of sockets) socket.destroy();
        return Response.json({ online });
      }
      default:
        return new Response("Unknown proof operation", { status: 404 });
    }
  },
});
console.log(
  JSON.stringify({
    ready: true,
    pid: child.pid,
    port: server.port,
    session,
    omp: reported,
    proofControls,
  })
);
for (const signal of ["SIGTERM", "SIGINT"] as const)
  process.on(signal, () => child.kill("SIGKILL"));
await child.exited;
await reading;
console.log(JSON.stringify({ exited: child.exitCode, signal: child.signalCode }));
process.exit(0);
