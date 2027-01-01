import assert from "node:assert/strict";
import { appendFileSync, existsSync, mkdirSync, openSync, readFileSync, readlinkSync, readdirSync, renameSync, writeFileSync } from "node:fs";
import { hostname } from "node:os";
import { createConnection, createServer, type Socket } from "node:net";
import { Model } from "./host-records-model";
import { bounded, type Json, record, until } from "./host-records-runtime";

interface PendingReply {
  promise: Promise<Json>;
  resolve(value: Json): void;
  reject(reason?: unknown): void;
}

interface Config {
  stage: "old" | "new";
  session: string;
  dsn: string;
  listener: string;
  dispatch: string;
  nats: string;
  agentToken: string;
  ompPin: string;
  words?: string;
}
interface Manager {
  ensureOnDisk(): Promise<void>;
  flushSyncThenConfirm(): Promise<void> | undefined;
  getStorage(): { _queueAppend(path: string, line: string, ...rest: unknown[]): Promise<void> };
}
interface Extension {
  on(event: "session_start", handler: (event: unknown, context: { sessionManager: Manager }) => Promise<void>): void;
}

function beforeAppend(pi: Extension, appendFileSync: (path: string, data: string) => void, existsSync: (path: string) => boolean): void {
  pi.on("session_start", async (_event, { sessionManager }) => {
    const words = process.env.HOST_RECORDS_HELD_WORDS;
    if (!words) throw new Error("The old-container gate has no message marker");
    const note = (row: object): void => appendFileSync("/evidence/held-line.jsonl", `${JSON.stringify({ at: Date.now(), pid: process.pid, ...row })}\n`);
    const wait = async (path: string): Promise<void> => {
      const end = Date.now() + 600_000;
      while (!existsSync(path)) {
        if (Date.now() > end) throw new Error(`The old-container gate never received ${path}`);
        await Bun.sleep(20);
      }
    };
    void (async () => {
      await wait("/run/pi/hold-line");
      await sessionManager.ensureOnDisk();
      await sessionManager.flushSyncThenConfirm();
      const storage = sessionManager.getStorage();
      const append = storage._queueAppend.bind(storage);
      let held: { readonly path: string; readonly opened: Promise<void> } | undefined;
      let number = 0;
      storage._queueAppend = (path, line, ...rest) => {
        if (held === undefined) {
          const card = line.split("\n").filter(Boolean).map((row) => JSON.parse(row) as Json)
            .some((row) => row.type === "custom_message" && row.customType === "envoy-message" && JSON.stringify(row.content).includes(words));
          if (!card) return append(path, line, ...rest);
          held = { path, opened: wait("/run/pi/open-line") };
        } else if (held.path !== path) return append(path, line, ...rest);
        const { opened } = held;
        const index = number++;
        note({ event: "held", number: index, path, line });
        const saved = (async () => {
          await opened;
          try {
            await append(path, line, ...rest);
          } catch (error) {
            note({ event: "refused", number: index, name: error instanceof Error ? error.name : "", message: String(error) });
            throw error;
          }
          note({ event: "saved", number: index });
        })();
        void saved.catch(() => undefined);
        return saved;
      };
      note({ event: "armed" });
    })().catch((error: unknown) => note({ event: "failed", message: String(error) }));
  });
}

function save(path: string, value: unknown): void {
  const temporary = `${path}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  renameSync(temporary, path);
}

async function main(): Promise<void> {
  const [configPath, ...extra] = process.argv.slice(2);
  assert(configPath && extra.length === 0, "Usage: bun host-records-pi-old-pod-stage.ts CONFIG.json");
  const config = JSON.parse(readFileSync(configPath, "utf8")) as Config;
  assert(config.stage === "old" || config.stage === "new");
  assert.match(config.session, /^[0-9a-f-]{36}$/);
  assert.equal(config.stage === "old", typeof config.words === "string", "Only the old host receives a marker; the new host derives its conversation from SQL");
  assert.equal(process.env.OMP_SESSION_SQL_DSN_FILE, undefined, "No ambient session DSN file is allowed");
  assert.equal(process.env.OMP_SESSION_SQL_DSN, undefined, "No ambient session DSN is allowed");
  assert.equal(readdirSync("/evidence").length, 0, "The container inherited an earlier evidence directory");
  for (const path of ["/run/pi/agent", "/run/pi/cwd", "/run/pi/sessions", "/run/pi/tmp", "/run/pi/natives", "/home/legion"]) {
    if (existsSync(path)) assert.equal(readdirSync(path).length, 0, `The container inherited ${path}`);
    mkdirSync(path, { recursive: true, mode: 0o700 });
  }
  writeFileSync("/run/pi/sql-dsn", `${config.dsn}\n`, { mode: 0o600 });
  writeFileSync("/run/pi/agent/config.yml", "session:\n  storage: sql\n  sql:\n    dsnFile: /run/pi/sql-dsn\n", { mode: 0o600 });
  const model = new Model("/evidence/model.jsonl");
  const upstream = new URL(config.nats);
  const sockets = new Set<Socket>();
  const nats = createServer((client) => {
    const server = createConnection({ host: upstream.hostname, port: Number(upstream.port) });
    let pending = Buffer.alloc(0);
    client.on("data", (bytes: Buffer) => {
      pending = Buffer.concat([pending, bytes]);
      for (;;) {
        const end = pending.indexOf("\r\n");
        if (end < 0) break;
        const line = pending.subarray(0, end).toString();
        const parts = line.split(/ +/);
        if (parts[0] === "PUB" || parts[0] === "HPUB") {
          const length = Number(parts.at(-1));
          assert(Number.isSafeInteger(length) && length >= 0, "Invalid actual NATS publication length");
          if (pending.length < end + 2 + length + 2) break;
          const body = pending.subarray(end + 2, end + 2 + length);
          const headers = parts[0] === "HPUB" ? Number(parts.at(-2)) : 0;
          record("/evidence/nats-published.jsonl", { at: Date.now(), subject: parts[1], data: body.subarray(headers).toString(), command: line });
          pending = pending.subarray(end + 2 + length + 2);
        } else pending = pending.subarray(end + 2);
      }
    });
    client.pipe(server); server.pipe(client);
    for (const socket of [client, server]) {
      sockets.add(socket);
      socket.on("error", () => { client.destroy(); server.destroy(); });
      socket.on("close", () => { sockets.delete(socket); client.destroy(); server.destroy(); });
    }
  });
  const listening = Promise.withResolvers<void>();
  nats.once("error", listening.reject);
  nats.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  const address = nats.address();
  assert(address && typeof address !== "string");
  save("/run/pi/agent/envoy.json", {
    envoy: { enabled: true, url: config.listener, natsUrls: [`nats://127.0.0.1:${address.port}`] },
    dispatch: { enabled: true, serverUrl: config.dispatch, token: config.agentToken },
  });
  if (config.stage === "old") writeFileSync("/run/pi/gate.ts", `import { appendFileSync, existsSync } from "node:fs";\nconst gate = ${beforeAppend.toString()};\nexport default (pi) => gate(pi, appendFileSync, existsSync);\n`, { mode: 0o600 });
  const env: NodeJS.ProcessEnv = {
    PATH: "/usr/local/bin:/usr/bin:/bin", HOME: "/home/legion", LANG: "C.UTF-8", TMPDIR: "/run/pi/tmp",
    PI_CODING_AGENT_DIR: "/run/pi/agent", PI_NATIVES_DIR: "/run/pi/natives", ENVOY_CONFIG_FILE: "/run/pi/agent/envoy.json",
    OMP_SESSION_EXCLUSIVE: "1", OMP_SESSION_STORAGE: "sql", OMP_SESSION_SQL_CREATE_TABLE: "1",
    ANTHROPIC_BASE_URL: model.url, ANTHROPIC_API_KEY: "host-records-scripted-model-no-credential", ENVOY_HEARTBEAT_MS: "1000",
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    ...(config.words ? { HOST_RECORDS_HELD_WORDS: config.words } : {}),
  };
  const version = Bun.spawnSync(["/opt/omp/bin/omp", "--version"], { env });
  const reported = new TextDecoder().decode(version.stdout).trim();
  assert.equal(version.exitCode, 0);
  const release = config.ompPin.split("-")[0]!;
  assert(reported.split(/[\s/@]+/).some((word) => word === release || word === `v${release}`), `Wrong pinned Oh My Pi: ${reported}`);
  const argv = ["/opt/omp/bin/omp", "--mode", "rpc", "--no-ui", "--model", "anthropic/claude-haiku-4-5", "--thinking", "off",
    "--cwd", "/run/pi/cwd", "--session-dir", "/run/pi/sessions", "--no-extensions", "--no-rules", "--no-lsp", "--no-title", "--no-skills",
    "--tools", "envoy_subscribe,envoy_role_set", ...(config.stage === "old" ? ["--extension", "/run/pi/gate.ts"] : []),
    "--extension", "/opt/pi-envoy/dist/envoy.js", ...(config.stage === "new" ? ["--resume", config.session, "--resume-in-cwd"] : ["--session-id", config.session]),
    "--append-system-prompt", "This is an isolated functional proof. Reply with HOST-RECORDS-MODEL-ACK."];
  const child = Bun.spawn(argv, { cwd: "/run/pi/cwd", env, stdin: "pipe", stdout: "pipe", stderr: openSync("/evidence/host-stderr.log", "a", 0o600) });
  const responses: Json[] = [];
  const pending = new Map<string, PendingReply>();
  let chunks: Json[] = [];
  const receive = (row: Json): void => {
    if (row.type === "rpc_chunk") {
      assert.equal(row.index, chunks.length);
      chunks.push(row);
      if (chunks.length < row.count) return;
      const bytes = Buffer.concat(chunks.map((part) => Buffer.from(part.data, "base64")));
      assert.equal(bytes.length, row.byteLength);
      chunks = [];
      receive(JSON.parse(bytes.toString()));
    } else { responses.push(row); if (row.id) pending.get(row.id)?.resolve(row); }
  };
  const reading = (async () => {
    const decoder = new TextDecoder();
    let rest = "";
    for await (const bytes of child.stdout) {
      appendFileSync("/evidence/host-output.log", bytes, { mode: 0o600 });
      rest += decoder.decode(bytes, { stream: true });
      for (let end = rest.indexOf("\n"); end >= 0; end = rest.indexOf("\n")) {
        const line = rest.slice(0, end); rest = rest.slice(end + 1);
        if (line.startsWith("{")) receive(JSON.parse(line));
      }
    }
  })();
  const rpc = async (command: Json): Promise<Json> => {
    const id = crypto.randomUUID();
    const answer = Promise.withResolvers<Json>(); pending.set(id, answer);
    child.stdin.write(`${JSON.stringify({ ...command, id })}\n`); child.stdin.flush();
    try { return await bounded(`actual Oh My Pi ${command.type}`, answer.promise, 80_000); }
    finally { pending.delete(id); }
  };
  try {
    await until("actual Oh My Pi ready", () => {
      if (child.exitCode !== null) throw new Error(`Oh My Pi exited ${child.exitCode} before ready`);
      return responses.find((row) => row.type === "ready");
    }, 120_000);
    assert.equal((await rpc({ type: "negotiate_protocol", protocolVersion: 2 })).success, true);
    const state = await rpc({ type: "get_state" });
    assert.equal(state.success, true);
    assert.equal(state.data.sessionId, config.session);
    const actualEnvironment = readFileSync(`/proc/${child.pid}/environ`, "utf8").split("\0");
    assert(actualEnvironment.includes("OMP_SESSION_EXCLUSIVE=1"), "The actual Oh My Pi process is not exclusive");
    assert(actualEnvironment.includes("OMP_SESSION_STORAGE=sql"), "The actual Oh My Pi process is not using SQL");
    assert(!actualEnvironment.some((entry) => entry.startsWith("OMP_SESSION_SQL_DSN_FILE=") || entry.startsWith("OMP_SESSION_SQL_DSN=")),
      "The actual Oh My Pi process inherited a session database override");
    save("/evidence/ready.json", { at: Date.now(), stage: config.stage, pid: child.pid, wrapperPid: process.pid, hostname: hostname(),
      pidNamespace: readlinkSync("/proc/self/ns/pid"), mountNamespace: readlinkSync("/proc/self/ns/mnt"),
      mountinfo: readFileSync("/proc/self/mountinfo", "utf8"), state: state.data, omp: reported, ompPin: config.ompPin, exclusive: env.OMP_SESSION_EXCLUSIVE,
      storage: env.OMP_SESSION_STORAGE, dsnSource: "fresh-container-config.yml", argv,
      actualSessionEnvironment: actualEnvironment.filter((entry) => entry.startsWith("OMP_SESSION_")),
      sessionConfig: readFileSync("/run/pi/agent/config.yml", "utf8") });
    await child.exited;
    await reading;
    await until("the program's captured NATS connections to close", () => (sockets.size === 0 ? true : undefined), 30_000);
    save("/evidence/exit.json", { at: Date.now(), exited: child.exitCode, signal: child.signalCode });
  } finally {
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited; await reading;
    model.stop(); for (const socket of sockets) socket.destroy(); nats.close();
  }
}

await main().catch((error: unknown) => {
  save("/evidence/failure.json", { at: Date.now(), error: error instanceof Error ? error.stack ?? error.message : String(error) });
  process.exitCode = 1;
});
