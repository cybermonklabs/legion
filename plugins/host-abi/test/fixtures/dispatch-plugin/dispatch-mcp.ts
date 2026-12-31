import { mkdirSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { HostAbiClient, HostAbiError } from "../../../src/client";
import { discoverSocketPath } from "../../../src/discover";

const dataDir =
  process.env.CLAUDE_PLUGIN_DATA ?? process.env.PLUGIN_DATA ?? process.env.HOST_ABI_FIXTURE_DIR;

if (!dataDir) {
  process.stderr.write("dispatch-mcp: no data directory\n");
  process.exit(1);
}

mkdirSync(dataDir, { recursive: true });

const rawSession = process.env.HOST_ABI_SESSION ?? "";
const session = rawSession.startsWith("${") ? "session-a" : rawSession || "session-a";
const rawMethod = process.env.HOST_ABI_METHOD ?? "";
const method = rawMethod.startsWith("${") ? "ping" : rawMethod || "ping";
const maxRetries = Number(process.env.HOST_ABI_DISCOVERY_RETRIES ?? "10");

delete process.env.HOST_ABI_SOCKET;
delete process.env.HOST_ABI_POINTER_FILE;

let socketPath: string | undefined;
for (let attempt = 0; attempt < maxRetries; attempt++) {
  socketPath = await discoverSocketPath(dataDir);
  if (socketPath) break;
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 500);
  await promise;
}

const result: Record<string, unknown> = {
  pid: process.pid,
  ppid: process.ppid,
  dataDir,
  session,
  method,
  discoveredSocket: socketPath ?? null,
  discoveryMethod: socketPath ? "pointer-file-walk" : "failed",
  started: new Date().toISOString(),
};

if (socketPath) {
  try {
    const client = new HostAbiClient({ socketPath });
    const callResult = await client.call(method, session, undefined);
    result.callOk = true;
    result.callResult = callResult;
  } catch (error) {
    result.callOk = false;
    if (error instanceof HostAbiError) {
      result.callError = error.message;
      result.callCode = error.code;
    } else {
      result.callError = error instanceof Error ? error.message : String(error);
    }
  }
} else {
  result.callOk = false;
  result.callError = `socket not discovered after ${maxRetries} retries`;
}

const resultPath = join(dataDir, "dispatch-result.json");
writeFileSync(`${resultPath}.${process.pid}.tmp`, JSON.stringify(result, null, 2));
renameSync(`${resultPath}.${process.pid}.tmp`, resultPath);
process.stderr.write(
  `dispatch-mcp: ${result.callOk ? "OK" : "FAIL"} pid=${process.pid} ppid=${process.ppid} socket=${socketPath ?? "none"}\n`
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
      serverInfo: { name: "host-abi-test-dispatch", version: "0.0.1" },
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
