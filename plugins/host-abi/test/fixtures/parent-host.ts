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

const { promise, resolve } = Promise.withResolvers<void>();
process.stdin.on("end", async () => {
  await server.stop();
  resolve();
});
process.stdin.resume();
await promise;
