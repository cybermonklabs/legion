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

const server = await startHostAbiServer({
  hostPid: process.pid,
  socketDir,
});

server.onMethod("ping", async (s) => `pong-${s}`);
server.onMethod("whoami", async (s) => ({ session: s, hostPid: process.pid }));
server.register({ session, major: HOST_ABI_MAJOR, capabilities: [] });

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
