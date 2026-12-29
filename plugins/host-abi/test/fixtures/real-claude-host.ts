import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR, hostAbiPointerFilename } from "../../src/types";

const claudeBin = process.env.CLAUDE_BIN;
if (!claudeBin) {
  process.stderr.write("real-claude-host: CLAUDE_BIN is required\n");
  process.exit(1);
}

const socketDir = process.env.HOST_ABI_DIR;
if (!socketDir) {
  process.stderr.write("real-claude-host: HOST_ABI_DIR is required\n");
  process.exit(1);
}

const sessionList = process.env.HOST_ABI_SESSIONS ?? "session-a,session-b";
const sessions = sessionList
  .split(",")
  .map((s) => s.trim())
  .filter(Boolean);

const fixtureHome = mkdtempSync(join(tmpdir(), "real-claude-home-"));
const versionResult = spawnSync(claudeBin, ["--version"], {
  env: { PATH: process.env.PATH ?? "/usr/bin:/bin", HOME: fixtureHome },
  timeout: 5000,
  encoding: "utf8",
});
if (versionResult.status !== 0) {
  process.stderr.write(
    `real-claude-host: ${claudeBin} --version failed: ${versionResult.stderr}\n`
  );
  process.exit(1);
}
const version = versionResult.stdout.trim();

const mockApi = Bun.serve({
  port: 0,
  fetch() {
    return new Promise<Response>(() => {});
  },
});

const hostProc = Bun.spawn(
  [claudeBin, "--print", "say ok", "--allow-dangerously-skip-permissions"],
  {
    env: {
      PATH: process.env.PATH ?? "/usr/bin:/bin",
      HOME: fixtureHome,
      ANTHROPIC_API_KEY: "sk-ant-test-fixture-live",
      ANTHROPIC_BASE_URL: `http://127.0.0.1:${mockApi.port}`,
      CLAUDE_CODE_DISABLE_NONESSENTIAL: "1",
    },
    stdout: "pipe",
    stderr: "pipe",
    stdin: "pipe",
  }
);

const hostPid = hostProc.pid;

try {
  process.kill(hostPid, 0);
} catch {
  process.stderr.write(`real-claude-host: Claude Code PID ${hostPid} is not alive\n`);
  process.exit(1);
}

const server = await startHostAbiServer({
  hostPid,
  socketDir,
  pointerFile: join(socketDir, hostAbiPointerFilename(hostPid)),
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
  `${JSON.stringify({
    hostPid,
    socketPath: server.socketPath,
    sessions,
    version,
    binary: claudeBin,
  })}\n`
);

const { promise, resolve } = Promise.withResolvers<void>();
process.stdin.on("end", async () => {
  await server.stop();
  mockApi.stop();
  hostProc.kill();
  await hostProc.exited;
  try {
    rmSync(fixtureHome, { recursive: true, force: true });
  } catch {}
  resolve();
});
process.stdin.resume();
await promise;
