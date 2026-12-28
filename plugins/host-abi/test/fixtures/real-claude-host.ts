/**
 * Fixture: a real Claude Code 2.1.311 binary running as a foreign host process.
 *
 * Purpose: provides a live Claude Code PID for cross-host refusal tests.
 * The binary stays alive using --print with a mock API that never responds,
 * so the PID is from a live process, not a dead one.
 *
 * The fixture starts a host-abi server bound to this live Claude Code PID.
 * When the test runner spawns children, they are NOT descendants of the
 * Claude Code PID, so their connections must be refused with UNAUTHORIZED_CALLER.
 *
 * Protocol:
 *   - Writes JSON to stdout: { hostPid, socketPath, sessions, version, binary }
 *   - Stays alive reading stdin; closes on stdin EOF
 *
 * Env:
 *   CLAUDE_BIN – path to Claude Code binary
 *   HOST_ABI_DIR – socket directory
 *   HOST_ABI_SESSIONS – comma-separated session names (default: session-a,session-b)
 *
 * Exit: non-zero if CLAUDE_BIN is missing or version doesn't match.
 */
import { spawnSync } from "node:child_process";
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR, HOST_ABI_POINTER_FILENAME } from "../../src/types";
import { join } from "node:path";

const claudeBin = process.env["CLAUDE_BIN"];
if (!claudeBin) {
  process.stderr.write("real-claude-host: CLAUDE_BIN is required\n");
  process.exit(1);
}

const socketDir = process.env["HOST_ABI_DIR"];
if (!socketDir) {
  process.stderr.write("real-claude-host: HOST_ABI_DIR is required\n");
  process.exit(1);
}

const sessionList = process.env["HOST_ABI_SESSIONS"] ?? "session-a,session-b";
const sessions = sessionList
  .split(",")
  .map((s) => s.trim())
  .filter(Boolean);

// Verify the binary version without keeping it alive.
const versionResult = spawnSync(claudeBin, ["--version"], {
  env: { PATH: process.env["PATH"] ?? "/usr/bin:/bin", HOME: "/tmp" },
  timeout: 5000,
  encoding: "utf8",
});
if (versionResult.status !== 0) {
  process.stderr.write(
    `real-claude-host: ${claudeBin} --version failed: ${versionResult.stderr}\n`,
  );
  process.exit(1);
}
const version = versionResult.stdout.trim();

// Start a mock API that never responds, keeping Claude Code alive.
const mockApi = Bun.serve({
  port: 0,
  fetch() {
    // Never resolve: the pending request keeps the Claude Code process alive.
    return new Promise<Response>(() => {});
  },
});

// Start the Claude Code binary as a live process.
// --print makes it connect to the mock API and block waiting for a response.
// The PID is from a genuinely running Claude Code process.
const hostProc = Bun.spawn(
  [claudeBin, "--print", "say ok", "--allow-dangerously-skip-permissions"],
  {
    env: {
      PATH: process.env["PATH"] ?? "/usr/bin:/bin",
      HOME: "/tmp",
      ANTHROPIC_API_KEY: "sk-ant-test-fixture-live",
      ANTHROPIC_BASE_URL: `http://127.0.0.1:${mockApi.port}`,
      CLAUDE_CODE_DISABLE_NONESSENTIAL: "1",
    },
    stdout: "pipe",
    stderr: "pipe",
    stdin: "pipe",
  },
);

const hostPid = hostProc.pid;

// Verify the process is alive.
try {
  process.kill(hostPid, 0);
} catch {
  process.stderr.write(
    `real-claude-host: Claude Code PID ${hostPid} is not alive\n`,
  );
  process.exit(1);
}

// Start the host-abi server with the Claude Code process's PID.
// Only descendants of this PID will pass the SO_PEERCRED check.
const server = await startHostAbiServer({
  hostPid,
  socketDir,
  pointerFile: join(socketDir, HOST_ABI_POINTER_FILENAME),
});

server.onMethod("ping", async (s) => `pong-${s}`);
server.onMethod("whoami", async (s) => ({
  session: s,
  hostPid,
  binary: claudeBin,
}));
server.onMethod("version", async () => version);

for (const session of sessions) {
  server.register({
    session,
    major: HOST_ABI_MAJOR,
    capabilities: ["publish", "subscribe"],
  });
}

process.stdout.write(
  JSON.stringify({
    hostPid,
    socketPath: server.socketPath,
    sessions,
    version,
    binary: claudeBin,
  }) + "\n",
);

// Keep alive until stdin closes.
const { promise, resolve } = Promise.withResolvers<void>();
process.stdin.on("end", async () => {
  await server.stop();
  mockApi.stop();
  hostProc.kill();
  await hostProc.exited;
  resolve();
});
process.stdin.resume();
await promise;
