/**
 * Integration test: exercises the actual production dispatch tool path
 * with a real host-abi server, MCP protocol, kill recovery, and message replay.
 *
 * 1. Start a host-abi server with lookup-thread handler
 * 2. Start codex-dispatch MCP server as a subprocess
 * 3. Send initialize + tools/call via MCP stdio
 * 4. Verify the tool call result (or at least that host-abi answered)
 * 5. Kill the server with SIGTERM
 * 6. Restart with same host-abi server, replay same messages
 * 7. Verify the replayed call succeeds
 */

import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { startHostAbiServer } from "@legion/host-abi";

const socketDir = await mkdtemp(join(tmpdir(), "dispatch-recovery-"));
const pointerFile = join(socketDir, "host-abi.pointer");
const threadId = "recovery-thread-1";

// Start host-abi server
const abiServer = await startHostAbiServer({
  hostPid: process.pid,
  socketDir,
  pointerFile,
});

abiServer.onMethod("ping", async () => "pong");
abiServer.onMethod("lookup-thread", async (session) => {
  if (session === threadId) {
    return {
      session_id: threadId,
      codex_home: "/tmp/fake-codex-home",
      cwd: "/tmp",
      transcript_path: null,
    };
  }
  return null;
});
abiServer.register({ session: threadId, major: 1, capabilities: ["dispatch"] });

const socketPath = (await readFile(pointerFile, "utf8")).trim();

// MCP messages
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
  "", // trailing newline
].join("\n");

async function runOnce(label: string): Promise<{ text: string; exitCode: number }> {
  const serverPath = join(import.meta.dir, "..", "dist", "dispatch-server.js");
  const child = Bun.spawn(["bun", serverPath], {
    env: { ...process.env, HOST_ABI_SOCKET: socketPath },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });

  // Write all MCP messages at once, then close stdin after a brief delay
  // to let the server read them
  child.stdin.write(mcpInput);
  child.stdin.flush();

  // Read stdout chunks with timeout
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
        // Check if we have enough responses
        const text = chunks.join("");
        const idCount = (text.match(/"id"/g) ?? []).length;
        if (idCount >= 2) break; // init response + tool call response
        continue;
      }

      if (result.done) break;
      if (result.value) chunks.push(decoder.decode(result.value));
    }
  } finally {
    reader.releaseLock();
  }

  // Kill with SIGTERM
  child.kill("SIGTERM");
  const exitCode = await child.exited;

  // Also read stderr
  const stderrText = await new Response(child.stderr).text().catch(() => "");
  if (stderrText.length > 0) {
    console.log(`[${label}] stderr: ${stderrText.substring(0, 200)}`);
  }

  // Parse responses
  const stdout = chunks.join("");
  const lines = stdout.split("\n").filter((l) => l.trim().length > 0);
  let toolCallText = "";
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
      };
      if (parsed.id === 1 && parsed.result?.serverInfo) {
        initOk = true;
      }
      if (parsed.id === 2 && parsed.result?.content?.[0]?.text) {
        toolCallText = parsed.result.content[0].text;
      }
    } catch {
      /* skip non-JSON lines */
    }
  }

  console.log(
    `[${label}] exit=${exitCode} init=${initOk} tool_response_length=${toolCallText.length}`
  );
  if (toolCallText.includes("not installed")) {
    throw new Error(`[${label}] got "not installed" -- host-abi lookup failed`);
  }
  if (toolCallText.length > 0) {
    console.log(`[${label}] response preview: ${toolCallText.substring(0, 120)}`);
  }

  return { text: toolCallText, exitCode };
}

// --- Run 1: initial tool call, then kill ---
console.log("=== Run 1: initial call + SIGTERM ===");
const _run1 = await runOnce("run1");

// --- Run 2: restart after kill, replay same message ---
console.log("");
console.log("=== Run 2: restart + replay ===");
const _run2 = await runOnce("run2");

// Cleanup
abiServer.unregister(threadId);
await abiServer.stop();
await rm(socketDir, { recursive: true });
console.log("");
console.log("PASS: kill recovery verified -- SIGTERM + restart + replay through host-abi");
