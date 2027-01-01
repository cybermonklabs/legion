import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR, hostAbiPointerFilename } from "../../src/types";

const codexBin = process.env.CODEX_BIN;
if (!codexBin) {
  process.stderr.write("real-codex-host: CODEX_BIN is required\n");
  process.exit(1);
}

const socketDir = process.env.HOST_ABI_DIR;
if (!socketDir) {
  process.stderr.write("real-codex-host: HOST_ABI_DIR is required\n");
  process.exit(1);
}

const threadList = process.env.HOST_ABI_THREADS ?? "thread-1,thread-2";
const threads = threadList
  .split(",")
  .map((s) => s.trim())
  .filter(Boolean);

const fixtureHome = mkdtempSync(join(tmpdir(), "real-codex-home-"));
const versionResult = spawnSync(codexBin, ["--version"], {
  env: { PATH: process.env.PATH ?? "/usr/bin:/bin", HOME: fixtureHome },
  timeout: 5000,
  encoding: "utf8",
});
if (versionResult.status !== 0) {
  process.stderr.write(`real-codex-host: ${codexBin} --version failed: ${versionResult.stderr}\n`);
  process.exit(1);
}
const version = versionResult.stdout.trim();

const codexHome = join(socketDir, ".codex-home");
mkdirSync(codexHome, { recursive: true });
const hostProc = Bun.spawn([codexBin, "app-server", "--stdio"], {
  env: {
    PATH: process.env.PATH ?? "/usr/bin:/bin",
    HOME: fixtureHome,
    CODEX_HOME: codexHome,
    OPENAI_API_KEY: "sk-test-fixture-live",
  },
  stdout: "pipe",
  stderr: "pipe",
  stdin: "pipe",
});

const hostPid = hostProc.pid;

try {
  process.kill(hostPid, 0);
} catch {
  process.stderr.write(`real-codex-host: Codex PID ${hostPid} is not alive\n`);
  process.exit(1);
}

const envoyDataDir = join(socketDir, "envoy-data");
const dispatchDataDir = join(socketDir, "dispatch-data");
mkdirSync(envoyDataDir, { recursive: true });
mkdirSync(dispatchDataDir, { recursive: true });

const server = await startHostAbiServer({
  hostPid,
  socketDir: envoyDataDir,
  pointerFile: join(envoyDataDir, hostAbiPointerFilename(hostPid)),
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
  `${JSON.stringify({
    hostPid,
    socketPath: server.socketPath,
    threads,
    version,
    binary: codexBin,
    envoyDataDir,
    dispatchDataDir,
  })}\n`
);

const { promise, resolve } = Promise.withResolvers<void>();
process.stdin.on("end", async () => {
  await server.stop();
  hostProc.kill();
  await hostProc.exited;
  try {
    rmSync(fixtureHome, { recursive: true, force: true });
  } catch {}
  resolve();
});
process.stdin.resume();
await promise;
