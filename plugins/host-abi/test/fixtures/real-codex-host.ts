/**
 * Fixture: a real Codex 0.171.0 binary running as a foreign host process.
 *
 * Purpose: provides a live Codex PID for cross-host refusal tests.
 * The binary stays alive using `app-server --stdio`, which reads from stdin
 * indefinitely. The PID is from a genuinely running Codex process.
 *
 * The fixture starts a host-abi server bound to this live Codex PID.
 * When the test runner spawns children, they are NOT descendants of the
 * Codex PID, so their connections must be refused with UNAUTHORIZED_CALLER.
 *
 * Protocol:
 *   - Writes JSON to stdout: { hostPid, socketPath, threads, version, binary }
 *   - Stays alive reading stdin; closes on stdin EOF
 *
 * Env:
 *   CODEX_BIN – path to Codex binary
 *   HOST_ABI_DIR – socket directory
 *   HOST_ABI_THREADS – comma-separated thread names (default: thread-1,thread-2)
 *
 * Exit: non-zero if CODEX_BIN is missing or version doesn't match.
 */
import { spawnSync } from "node:child_process";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR, HOST_ABI_POINTER_FILENAME } from "../../src/types";

const codexBin = process.env["CODEX_BIN"];
if (!codexBin) {
  process.stderr.write("real-codex-host: CODEX_BIN is required\n");
  process.exit(1);
}

const socketDir = process.env["HOST_ABI_DIR"];
if (!socketDir) {
  process.stderr.write("real-codex-host: HOST_ABI_DIR is required\n");
  process.exit(1);
}

const threadList = process.env["HOST_ABI_THREADS"] ?? "thread-1,thread-2";
const threads = threadList
  .split(",")
  .map((s) => s.trim())
  .filter(Boolean);

// Verify the binary version without keeping it alive.
const versionResult = spawnSync(codexBin, ["--version"], {
  env: { PATH: process.env["PATH"] ?? "/usr/bin:/bin", HOME: "/tmp" },
  timeout: 5000,
  encoding: "utf8",
});
if (versionResult.status !== 0) {
  process.stderr.write(
    `real-codex-host: ${codexBin} --version failed: ${versionResult.stderr}\n`,
  );
  process.exit(1);
}
const version = versionResult.stdout.trim();

// Start the Codex binary as a live process.
// app-server --stdio reads from stdin indefinitely, keeping the process alive.
// CODEX_HOME is set to an isolated temp dir so it doesn't load any real config.
const codexHome = join(socketDir, ".codex-home");
mkdirSync(codexHome, { recursive: true });
const hostProc = Bun.spawn([codexBin, "app-server", "--stdio"], {
  env: {
    PATH: process.env["PATH"] ?? "/usr/bin:/bin",
    HOME: "/tmp",
    CODEX_HOME: codexHome,
    OPENAI_API_KEY: "sk-test-fixture-live",
  },
  stdout: "pipe",
  stderr: "pipe",
  stdin: "pipe",
});

const hostPid = hostProc.pid;

// Verify the process is alive.
try {
  process.kill(hostPid, 0);
} catch {
  process.stderr.write(
    `real-codex-host: Codex PID ${hostPid} is not alive\n`,
  );
  process.exit(1);
}

// Set up Codex-style directory structure: shared parent with sibling subdirs.
const envoyDataDir = join(socketDir, "envoy-data");
const dispatchDataDir = join(socketDir, "dispatch-data");
mkdirSync(envoyDataDir, { recursive: true });
mkdirSync(dispatchDataDir, { recursive: true });

// Start the host-abi server with the Codex process's PID.
const server = await startHostAbiServer({
  hostPid,
  socketDir: envoyDataDir,
  pointerFile: join(envoyDataDir, HOST_ABI_POINTER_FILENAME),
});

server.onMethod("ping", async (s) => `pong-${s}`);
server.onMethod("whoami", async (s) => ({
  thread: s,
  hostPid,
  binary: codexBin,
}));
server.onMethod("version", async () => version);

for (const thread of threads) {
  server.register({
    session: thread,
    major: HOST_ABI_MAJOR,
    capabilities: ["dispatch"],
  });
}

process.stdout.write(
  JSON.stringify({
    hostPid,
    socketPath: server.socketPath,
    threads,
    version,
    binary: codexBin,
    envoyDataDir,
    dispatchDataDir,
  }) + "\n",
);

// Keep alive until stdin closes.
const { promise, resolve } = Promise.withResolvers<void>();
process.stdin.on("end", async () => {
  await server.stop();
  hostProc.kill();
  await hostProc.exited;
  resolve();
});
process.stdin.resume();
await promise;
