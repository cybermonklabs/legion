import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hostAbiPointerFilename, startHostAbiServer } from "@legion/host-abi";

const threadId = "discovery-thread-1";

let lookupCalls = 0;
const lookupThreadsSeen = new Set<string>();

const root = await mkdtemp(join(tmpdir(), "dispatch-discovery-"));
const envoyDir = join(root, "codex-envoy-test");
const dispatchDir = join(root, "codex-dispatch-test");
await mkdir(envoyDir, { recursive: true });
await mkdir(dispatchDir, { recursive: true });

const pointerFile = join(envoyDir, hostAbiPointerFilename(process.pid));
const abiServer = await startHostAbiServer({
  hostPid: process.pid,
  pointerFile,
});

abiServer.onMethod("ping", async () => "pong");
abiServer.onMethod("lookup-thread", async (session) => {
  lookupThreadsSeen.add(session as string);
  if (session !== threadId) {
    throw new Error(`lookup-thread called with unexpected thread: ${session}`);
  }
  lookupCalls++;
  return {
    session_id: threadId,
    codex_home: "/tmp/fake-codex-home",
    cwd: "/tmp",
    transcript_path: null,
  };
});
abiServer.register({ session: threadId, major: 1, capabilities: ["dispatch"] });

const mcpInput = [
  JSON.stringify({
    jsonrpc: "2.0",
    id: 1,
    method: "initialize",
    params: {
      protocolVersion: "2024-11-05",
      capabilities: {},
      clientInfo: { name: "test", version: "0.1" },
    },
  }),
  JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }),
  JSON.stringify({
    jsonrpc: "2.0",
    id: 2,
    method: "tools/call",
    params: { name: "dispatch", arguments: { args: ["--help"] }, _meta: { threadId } },
  }),
  "",
].join("\n");

const serverPath = join(import.meta.dir, "..", "dist", "dispatch-server.js");

const env: Record<string, string> = {};
for (const [key, value] of Object.entries(process.env)) {
  if (
    key !== "HOST_ABI_SOCKET" &&
    key !== "HOST_ABI_POINTER_FILE" &&
    value !== undefined
  ) {
    env[key] = value;
  }
}
env["PLUGIN_DATA"] = dispatchDir;

const child = Bun.spawn(["bun", serverPath], {
  env,
  stdin: "pipe",
  stdout: "pipe",
  stderr: "pipe",
});

child.stdin.write(mcpInput);
child.stdin.flush();

const deadline = Date.now() + 10_000;
const chunks: string[] = [];
const decoder = new TextDecoder();
const reader = child.stdout.getReader();

try {
  while (Date.now() < deadline) {
    const result = await Promise.race([
      reader.read(),
      Bun.sleep(500).then(() => ({ done: false, value: undefined, timeout: true }) as const),
    ]);
    if ("timeout" in result) {
      const text = chunks.join("");
      const idCount = (text.match(/"id"/g) ?? []).length;
      if (idCount >= 2) break;
      continue;
    }
    if (result.done) break;
    if (result.value) chunks.push(decoder.decode(result.value));
  }
} finally {
  reader.releaseLock();
}

child.kill("SIGTERM");
await child.exited;

const stderrText = await new Response(child.stderr).text().catch(() => "");
if (stderrText.length > 0) {
  console.log(`stderr: ${stderrText.substring(0, 300)}`);
}

const stdout = chunks.join("");
const lines = stdout.split("\n").filter((l) => l.trim().length > 0);
let toolCallText = "";
let toolIsError: boolean | undefined;
let initOk = false;

for (const line of lines) {
  try {
    const parsed = JSON.parse(line) as {
      id?: number;
      result?: {
        content?: Array<{ text: string }>;
        isError?: boolean;
        serverInfo?: { name: string };
      };
      error?: { code?: number; message: string };
    };
    if (parsed.error) {
      throw new Error(`RPC error: ${parsed.error.message}`);
    }
    if (parsed.id === 1 && parsed.result?.serverInfo) {
      initOk = true;
    }
    if (parsed.id === 2) {
      toolCallText = parsed.result?.content?.[0]?.text ?? "";
      toolIsError = parsed.result?.isError;
    }
  } catch (e) {
    if (e instanceof Error && e.message.startsWith("RPC error:")) throw e;
  }
}

if (!initOk) {
  throw new Error("MCP init response missing or invalid");
}
if (toolCallText.length === 0) {
  throw new Error("tool call returned no response -- discovery may have failed");
}
if (toolIsError === true) {
  throw new Error(`tool call returned isError: ${toolCallText}`);
}
if (!toolCallText.trimEnd().endsWith("[exit 0]")) {
  throw new Error(
    `response does not end with [exit 0]: ${toolCallText.substring(toolCallText.length - 40)}`
  );
}
if (!toolCallText.includes("Usage: dispatch <command> [flags]")) {
  throw new Error("response missing dispatch --help header");
}
if (lookupCalls === 0) {
  throw new Error("lookup-thread was never called -- sibling discovery did not reach the server");
}
if (lookupThreadsSeen.size !== 1 || !lookupThreadsSeen.has(threadId)) {
  throw new Error(
    `lookup-thread called with unexpected threads: ${[...lookupThreadsSeen].join(", ")}`
  );
}

console.log(`ok: lookups=${lookupCalls} response=${toolCallText.substring(0, 80)}`);

abiServer.unregister(threadId);
await abiServer.stop();
await rm(root, { recursive: true });

console.log(`PASS: sibling discovery verified -- ${lookupCalls} lookup-thread call(s), dispatch found host-abi pointer in codex-envoy sibling without env overrides`);
