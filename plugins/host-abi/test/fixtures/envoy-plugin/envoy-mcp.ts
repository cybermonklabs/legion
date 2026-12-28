/**
 * Fixture MCP server: envoy plugin for acceptance tests.
 *
 * Speaks MCP protocol on stdio (required by both Claude Code and Codex).
 * Starts a host-abi server bound to the host process's PID (ppid),
 * writes pointer and PID info to the data directory, and stays alive
 * until the host terminates the connection.
 *
 * Env:
 *   CLAUDE_PLUGIN_DATA / PLUGIN_DATA – data dir written by the host
 *   HOST_ABI_FIXTURE_DIR – override data dir (for direct testing)
 *   HOST_ABI_SESSIONS – comma-separated session names to register
 */
import { writeFileSync, mkdirSync } from "node:fs";
import { join, resolve } from "node:path";
import { startHostAbiServer } from "../../../src/server";
import { HOST_ABI_MAJOR, HOST_ABI_POINTER_FILENAME } from "../../../src/types";

// Determine the data directory: host-provided first, manual override second.
const dataDir =
  process.env["CLAUDE_PLUGIN_DATA"] ??
  process.env["PLUGIN_DATA"] ??
  process.env["HOST_ABI_FIXTURE_DIR"];

if (!dataDir) {
  process.stderr.write("envoy-mcp: no data directory (CLAUDE_PLUGIN_DATA, PLUGIN_DATA, HOST_ABI_FIXTURE_DIR)\n");
  process.exit(1);
}

mkdirSync(dataDir, { recursive: true });

const rawSessions = process.env["HOST_ABI_SESSIONS"] ?? "";
const sessionsStr = rawSessions.startsWith("${") ? "session-a,session-b" : (rawSessions || "session-a,session-b");
const sessions = sessionsStr.split(",").map((s) => s.trim()).filter(Boolean);

const hostPid = process.ppid;

// Start the host-abi server with the host process's PID for SO_PEERCRED checks.
const server = await startHostAbiServer({
  hostPid,
  socketDir: dataDir,
  pointerFile: join(dataDir, HOST_ABI_POINTER_FILENAME),
});

server.onMethod("ping", async (s) => `pong-${s}`);
server.onMethod("whoami", async (s) => ({
  session: s,
  hostPid,
  pluginPid: process.pid,
  pluginPpid: process.ppid,
}));

for (const session of sessions) {
  server.register({
    session,
    major: HOST_ABI_MAJOR,
    capabilities: ["publish", "subscribe"],
  });
}

// Write data for the test to read after the host exits.
const info = {
  pid: process.pid,
  ppid: process.ppid,
  hostPid,
  socketPath: server.socketPath,
  dataDir,
  sessions,
  started: new Date().toISOString(),
};
writeFileSync(join(dataDir, "envoy-info.json"), JSON.stringify(info, null, 2));
process.stderr.write(`envoy-mcp: started pid=${process.pid} ppid=${process.ppid} socket=${server.socketPath}\n`);

// --- MCP protocol handler on stdio ---

let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk: string) => {
  buffer += chunk;
  let nl: number;
  while ((nl = buffer.indexOf("\n")) >= 0) {
    const line = buffer.slice(0, nl).trim();
    buffer = buffer.slice(nl + 1);
    if (line.length === 0) continue;
    try {
      handleMessage(JSON.parse(line));
    } catch {
      // Ignore malformed messages
    }
  }
});

function handleMessage(msg: { jsonrpc?: string; id?: number | string; method?: string }): void {
  if (msg.method === "initialize") {
    respond(msg.id, {
      protocolVersion: "2024-11-05",
      capabilities: { tools: { listChanged: false } },
      serverInfo: { name: "host-abi-test-envoy", version: "0.0.1" },
    });
  } else if (msg.method === "notifications/initialized") {
    // No response for notifications
  } else if (msg.method === "tools/list") {
    respond(msg.id, { tools: [] });
  } else if (msg.method === "ping") {
    respond(msg.id, {});
  } else if (msg.id !== undefined) {
    respond(msg.id, {});
  }
}

function respond(id: number | string | undefined, result: unknown): void {
  if (id === undefined) return;
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id, result }) + "\n");
}

// Keep alive and clean up on exit.
process.stdin.resume();
process.on("SIGINT", async () => {
  await server.stop();
  process.exit(0);
});
process.on("SIGTERM", async () => {
  await server.stop();
  process.exit(0);
});
