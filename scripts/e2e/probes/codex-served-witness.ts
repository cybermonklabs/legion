import { appendFileSync, readFileSync, readlinkSync, statSync } from "node:fs";
import { basename } from "node:path";
import { createInterface } from "node:readline";

export const markerKey = "DISPATCH_CODEX_PROCESS";

export interface ProcessInfo {
  pid: number;
  ppid: number;
  start: string;
  comm: string;
  executable: string | null;
  identity: string | null;
}

export function processInfo(pid: number): ProcessInfo {
  const proc = `/proc/${pid}`;
  const stat = readFileSync(`${proc}/stat`, "utf8");
  const close = stat.lastIndexOf(")");
  const comm = stat.slice(stat.indexOf("(") + 1, close);
  const fields = stat.slice(close + 2).trim().split(/\s+/);
  let executable: string | null = null;
  let identity: string | null = null;
  try {
    executable = readlinkSync(`${proc}/exe`);
    const file = statSync(`${proc}/exe`, { bigint: true });
    identity = `${file.dev}:${file.ino}`;
  } catch (error) {
    if (!["ENOENT", "EACCES", "EPERM", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) throw error;
  }
  return { pid, ppid: Number(fields[1]), start: fields[19], comm, executable, identity };
}

export function procMarker(pid: number) {
  try {
    const entries = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0");
    return entries.find((entry) => entry.startsWith(`${markerKey}=`))?.slice(markerKey.length + 1) ?? null;
  } catch (error) {
    if (["ENOENT", "EACCES", "EPERM", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) return null;
    throw error;
  }
}

export function witness(file: string, route: string, event: string, codexIdentity: string) {
  const ancestry: ProcessInfo[] = [];
  let ancestryError: string | null = null;
  for (let pid = process.pid; pid > 0;) {
    try {
      const entry = processInfo(pid);
      ancestry.push(entry);
      pid = entry.ppid;
    } catch (error) {
      ancestryError = `pid ${pid}: ${(error as NodeJS.ErrnoException).code ?? String(error)}`;
      break;
    }
  }
  const nearest = ancestry.slice(1).find((entry) =>
    entry.identity === codexIdentity || entry.comm === "codex" ||
    (entry.executable && basename(entry.executable) === "codex")
  ) ?? null;
  const row = {
    route, event, pid: process.pid, ancestry, ancestryError, nearest,
    marker: process.env[markerKey] ?? null,
    nearestMarker: nearest ? procMarker(nearest.pid) : null,
    thread: process.env.CODEX_THREAD_ID ?? null,
    call: process.env.CODEX_TOOL_CALL_ID ?? null,
  };
  appendFileSync(file, `${JSON.stringify(row)}\n`, { mode: 0o600 });
  return row;
}

if (import.meta.main) {
  const [mode, file, label, identity] = process.argv.slice(2);
  if (!file || !label || !identity) throw new Error("expected mode, evidence file, label and executable identity");
  if (mode === "shell") {
    witness(file, label, "exec", identity);
    console.log(`recorded ${label}`);
  } else if (mode === "mcp") {
    witness(file, label, "start", identity);
    const name = `witness_${label}`;
    const lines = createInterface({ input: process.stdin });
    for await (const line of lines) {
      const packet = JSON.parse(line);
      if (packet.id === undefined) continue;
      let result: unknown;
      switch (packet.method) {
        case "initialize":
          result = { protocolVersion: packet.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name, version: "1" } };
          break;
        case "tools/list":
          result = { tools: [{ name, description: "Record this server's process ancestry", inputSchema: { type: "object", properties: { route: { type: "string" } }, required: ["route"] } }] };
          break;
        case "tools/call":
          if (packet.params.name !== name) throw new Error(`Unexpected tool ${packet.params.name}`);
          witness(file, `${packet.params.arguments.route}/${label}`, "call", identity);
          result = { content: [{ type: "text", text: `recorded ${name}` }] };
          break;
        case "ping":
          result = {};
          break;
        default:
          console.log(JSON.stringify({ jsonrpc: "2.0", id: packet.id, error: { code: -32601, message: "Method not found" } }));
          continue;
      }
      console.log(JSON.stringify({ jsonrpc: "2.0", id: packet.id, result }));
      if (packet.method === "tools/list") witness(file, label, "listed", identity);
    }
  } else {
    throw new Error(`Unknown witness mode ${mode}`);
  }
}
