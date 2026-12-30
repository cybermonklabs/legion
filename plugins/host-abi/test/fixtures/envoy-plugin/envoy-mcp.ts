import { mkdirSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { startHostAbiServer } from "../../../src/server";
import { HOST_ABI_MAJOR, hostAbiPointerFilename } from "../../../src/types";

const dataDir =
  process.env.CLAUDE_PLUGIN_DATA ?? process.env.PLUGIN_DATA ?? process.env.HOST_ABI_FIXTURE_DIR;

if (!dataDir) {
  process.stderr.write(
    "envoy-mcp: no data directory (CLAUDE_PLUGIN_DATA, PLUGIN_DATA, HOST_ABI_FIXTURE_DIR)\n"
  );
  process.exit(1);
}

mkdirSync(dataDir, { recursive: true });

const rawSessions = process.env.HOST_ABI_SESSIONS ?? "";
const sessionsStr = rawSessions.startsWith("${")
  ? "session-a,session-b"
  : rawSessions || "session-a,session-b";
const sessions = sessionsStr
  .split(",")
  .map((s) => s.trim())
  .filter(Boolean);

const hostPid = process.ppid;

const server = await startHostAbiServer({
  hostPid,
  socketDir: dataDir,
  pointerFile: join(dataDir, hostAbiPointerFilename(hostPid)),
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

const info = {
  pid: process.pid,
  ppid: process.ppid,
  hostPid,
  socketPath: server.socketPath,
  dataDir,
  sessions,
  started: new Date().toISOString(),
};
const infoPath = join(dataDir, "envoy-info.json");
writeFileSync(`${infoPath}.${process.pid}.tmp`, JSON.stringify(info, null, 2));
renameSync(`${infoPath}.${process.pid}.tmp`, infoPath);
process.stderr.write(
  `envoy-mcp: started pid=${process.pid} ppid=${process.ppid} socket=${server.socketPath}\n`
);

let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk: string) => {
  buffer += chunk;
  let nl = buffer.indexOf("\n");
  while (nl >= 0) {
    const line = buffer.slice(0, nl).trim();
    buffer = buffer.slice(nl + 1);
    if (line.length > 0) {
      try {
        handleMessage(JSON.parse(line));
      } catch {}
    }
    nl = buffer.indexOf("\n");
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
  process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", id, result })}\n`);
}

process.stdin.resume();
process.on("SIGINT", async () => {
  await server.stop();
  process.exit(0);
});
process.on("SIGTERM", async () => {
  await server.stop();
  process.exit(0);
});
