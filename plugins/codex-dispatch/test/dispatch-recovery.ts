import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hostAbiPointerFilename, startHostAbiServer } from "@legion/host-abi";

const socketDir = await mkdtemp(join(tmpdir(), "dispatch-recovery-"));
const pointerFile = join(socketDir, hostAbiPointerFilename(process.pid));
const threadId = "recovery-thread-1";

let lookupCalls = 0;
const lookupThreadsSeen = new Set<string>();

const abiServer = await startHostAbiServer({
  hostPid: process.pid,
  socketDir,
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

const socketPath = (await readFile(pointerFile, "utf8")).trim();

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

async function runOnce(label: string): Promise<{ text: string; exitCode: number }> {
  const before = lookupCalls;
  const serverPath = join(import.meta.dir, "..", "dist", "dispatch-server.js");
  const child = Bun.spawn(["bun", serverPath], {
    env: { ...process.env, HOST_ABI_SOCKET: socketPath },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });

  child.stdin.write(mcpInput);
  child.stdin.flush();

  const deadline = Date.now() + 8_000;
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
  const exitCode = await child.exited;

  const stderrText = await new Response(child.stderr).text().catch(() => "");
  if (stderrText.length > 0) {
    console.log(`[${label}] stderr: ${stderrText.substring(0, 200)}`);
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
        throw new Error(`[${label}] RPC error: ${parsed.error.message}`);
      }
      if (parsed.id === 1 && parsed.result?.serverInfo) {
        initOk = true;
      }
      if (parsed.id === 2) {
        toolCallText = parsed.result?.content?.[0]?.text ?? "";
        toolIsError = parsed.result?.isError;
      }
    } catch (e) {
      if (e instanceof Error && e.message.includes("RPC error:")) throw e;
    }
  }

  if (!initOk) {
    throw new Error(`[${label}] MCP init response missing or invalid`);
  }
  if (toolCallText.length === 0) {
    throw new Error(`[${label}] tool call returned no response`);
  }
  if (toolIsError === true) {
    throw new Error(`[${label}] tool call returned isError: ${toolCallText}`);
  }
  if (!toolCallText.trimEnd().endsWith("[exit 0]")) {
    throw new Error(
      `[${label}] response does not end with [exit 0]: ${toolCallText.substring(toolCallText.length - 40)}`
    );
  }
  if (!toolCallText.includes("Usage: dispatch <command> [flags]")) {
    throw new Error(`[${label}] response missing dispatch --help header`);
  }
  const after = lookupCalls;
  if (after <= before) {
    throw new Error(`[${label}] lookup-thread was not called (before=${before} after=${after})`);
  }
  if (lookupThreadsSeen.size !== 1 || !lookupThreadsSeen.has(threadId)) {
    throw new Error(
      `[${label}] lookup-thread called with unexpected threads: ${[...lookupThreadsSeen].join(", ")}`
    );
  }
  console.log(`[${label}] ok: lookups=${after - before} response=${toolCallText.substring(0, 80)}`);

  return { text: toolCallText, exitCode };
}

console.log("=== Run 1: initial call + SIGTERM ===");
const run1 = await runOnce("run1");
if (run1.text.length === 0) throw new Error("run1: empty tool response");

console.log("");
console.log("=== Run 2: restart + replay ===");
const run2 = await runOnce("run2");
if (run2.text.length === 0) throw new Error("run2: empty tool response");

if (lookupCalls < 2) {
  throw new Error(`expected at least 2 lookup-thread calls across both runs, got ${lookupCalls}`);
}

abiServer.unregister(threadId);
await abiServer.stop();
await rm(socketDir, { recursive: true });
console.log("");
console.log(`PASS: kill recovery verified -- ${lookupCalls} lookup-thread calls, SIGTERM + restart + replay through host-abi`);
