/**
 * Fixture process for the shared-directory isolation test.
 *
 * Env:
 *   SHARED_DIR — the shared data directory for pointer files
 *
 * Starts a host-abi server with hostPid=process.pid, writes a per-pid
 * pointer file into SHARED_DIR, registers one session, then listens on
 * stdin for newline-delimited commands:
 *
 *   discover  — runs discoverSocketPath(SHARED_DIR) and prints the result
 *   stop      — stops the server and exits
 */
import { join } from "node:path";
import { HostAbiClient } from "../../src/client";
import { discoverSocketPath } from "../../src/discover";
import { startHostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR, hostAbiPointerFilename } from "../../src/types";

const sharedDir = process.env.SHARED_DIR;
if (!sharedDir) {
  process.stderr.write("shared-dir-host: SHARED_DIR is required\n");
  process.exit(1);
}

const session = `session-${process.pid}`;

const server = await startHostAbiServer({
  hostPid: process.pid,
  pointerFile: join(sharedDir, hostAbiPointerFilename(process.pid)),
});

server.onMethod("whoami", async (s) => ({ session: s, hostPid: process.pid }));
server.register({ session, major: HOST_ABI_MAJOR, capabilities: [] });

process.stdout.write(
  `${JSON.stringify({ pid: process.pid, session, socketPath: server.socketPath })}\n`
);

const reader = Bun.stdin.stream().getReader();
const decoder = new TextDecoder();
let buf = "";

while (true) {
  const { done, value } = await reader.read();
  if (done) break;
  buf += decoder.decode(value, { stream: true });
  let nl = buf.indexOf("\n");
  while (nl >= 0) {
    const cmd = buf.slice(0, nl).trim();
    buf = buf.slice(nl + 1);

    if (cmd === "discover") {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const socket = await discoverSocketPath(sharedDir);
      process.stdout.write(`${JSON.stringify({ discovered: socket ?? null })}\n`);
    } else if (cmd === "connect") {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const socket = await discoverSocketPath(sharedDir);
      if (!socket) {
        process.stdout.write(`${JSON.stringify({ connected: false, error: "no socket" })}\n`);
      } else {
        try {
          const client = new HostAbiClient({ socketPath: socket });
          const conn = await client.connect(session);
          const result = await conn.call("whoami");
          conn.close();
          process.stdout.write(`${JSON.stringify({ connected: true, result })}\n`);
        } catch (err) {
          const e = err instanceof Error ? err : new Error(String(err));
          process.stdout.write(
            `${JSON.stringify({ connected: false, error: e.message, code: "code" in e ? (e as { code: string }).code : undefined })}\n`
          );
        }
      }
    } else if (cmd === "stop") {
      await server.stop();
      process.stdout.write(`${JSON.stringify({ stopped: true })}\n`);
      process.exit(0);
    }

    nl = buf.indexOf("\n");
  }
}
