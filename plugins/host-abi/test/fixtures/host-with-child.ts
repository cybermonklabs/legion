/**
 * Fixture: a real host process that starts a host-abi server AND spawns
 * its own child to make a call. The child is a genuine descendant of this
 * process (not of the test runner).
 *
 * Env:
 *   HOST_ABI_DIR – directory for the socket
 *   HOST_ABI_SESSION – session to register and bind
 *   HOST_ABI_CALL_SOCKET – (optional) socket to have the child call INSTEAD
 *                          of this host's own socket. Used for cross-host tests.
 *   HOST_ABI_CALL_SESSION – (optional) session for the child to bind when
 *                           calling a different socket.
 *   HOST_ABI_METHOD – (optional) method name, default "ping"
 *
 * Writes to stdout: JSON with { hostPid, childPid, childResult }
 * where childResult is the JSON the child wrote.
 */
import { join } from "node:path";
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR } from "../../src/types";

const socketDir = process.env["HOST_ABI_DIR"];
if (!socketDir) {
  process.stdout.write(JSON.stringify({ error: "HOST_ABI_DIR required" }) + "\n");
  process.exit(1);
}

const session = process.env["HOST_ABI_SESSION"] ?? "test-session";
const callSocket = process.env["HOST_ABI_CALL_SOCKET"];
const callSession = process.env["HOST_ABI_CALL_SESSION"] ?? session;
const method = process.env["HOST_ABI_METHOD"] ?? "ping";

// Start the server in this process (the real host).
const server = await startHostAbiServer({
  hostPid: process.pid,
  socketDir,
});

server.onMethod("ping", async (s) => `pong-${s}`);
server.onMethod("whoami", async (s) => ({ session: s, hostPid: process.pid }));
server.register({ session, major: HOST_ABI_MAJOR, capabilities: [] });

// Spawn a child process to make the call.
// The child is a genuine descendant of this process.
const clientFixture = join(import.meta.dir, "client-call.ts");
const targetSocket = callSocket ?? server.socketPath;

const child = Bun.spawn(["bun", "run", clientFixture], {
  env: {
    ...process.env,
    HOST_ABI_SOCKET: targetSocket,
    HOST_ABI_SESSION: callSession,
    HOST_ABI_METHOD: method,
  },
  stdout: "pipe",
  stderr: "pipe",
});

const childText = await new Response(child.stdout).text();
await child.exited;

let childResult: unknown;
try {
  childResult = JSON.parse(childText);
} catch {
  childResult = { ok: false, error: `child output: ${childText}` };
}

await server.stop();

process.stdout.write(
  JSON.stringify({
    hostPid: process.pid,
    childPid: child.pid,
    socketPath: server.socketPath,
    childResult,
  }) + "\n",
);
