/**
 * Fixture: a real parent process that starts a host-abi server with its own PID.
 *
 * Usage:
 *   bun run test/fixtures/parent-host.ts
 *
 * Env:
 *   HOST_ABI_DIR – directory for the socket
 *
 * Writes to stdout: JSON with { socketPath, hostPid }
 * Then waits for stdin to close (parent controls its lifetime).
 */
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR } from "../../src/types";

const socketDir = process.env["HOST_ABI_DIR"];
if (!socketDir) {
  process.stdout.write(JSON.stringify({ error: "HOST_ABI_DIR required" }));
  process.exit(1);
}

const session = process.env["HOST_ABI_SESSION"] ?? "test-session";

const server = await startHostAbiServer({
  hostPid: process.pid,
  socketDir,
});

server.onMethod("ping", async (s) => `pong-${s}`);
server.onMethod("whoami", async (s) => ({ session: s, hostPid: process.pid }));
server.register({ session, major: HOST_ABI_MAJOR, capabilities: [] });

process.stdout.write(
  JSON.stringify({ socketPath: server.socketPath, hostPid: process.pid }) + "\n",
);

// Keep alive until stdin closes (parent kills us by closing stdin).
const { promise, resolve } = Promise.withResolvers<void>();
process.stdin.on("end", async () => {
  await server.stop();
  resolve();
});
process.stdin.resume();
await promise;
