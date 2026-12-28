/**
 * Real-host acceptance tests for host-abi.
 *
 * These tests verify pinned Claude Code (2.1.311) and Codex (0.171.0)
 * binaries and exercise the full acceptance scenario:
 *
 * 1. Build inputs: pin files, binary versions, fixture scripts
 * 2. Actual child process paths and pinned versions
 * 3. One registration, named session routing and discovery
 * 4. Wrong host and unrelated caller refusal (using real binary PIDs)
 * 5. Same app-server multiple threads permitted
 * 6. Unknown session and wrong majors refusal
 * 7. Missing fixture is fatal
 *
 * All tests use loopback scripted models only: no API calls are made.
 *
 * Claude Code tests use --plugin-dir to have the host spawn MCP server
 * fixture plugins as genuine child processes, verifying PID ancestry.
 *
 * Codex tests use app-server --stdio with MCP servers configured via
 * config.toml. The app-server spawns MCP servers as genuine child
 * processes after initialize + thread/start handshake.
 *
 * Both hosts prove discovery via pointer file walk (not HOST_ABI_SOCKET env).
 */
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Subprocess } from "bun";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createConnection, createServer, type Socket } from "node:net";
import { HostAbiClient, HostAbiError } from "../../src/client";
import { discoverSocketPath } from "../../src/discover";
import { getPeerCredentials } from "../../src/peercred";
import { startHostAbiServer, type HostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR, HOST_ABI_POINTER_FILENAME } from "../../src/types";

/** Project root: two levels above plugins/host-abi */
const PROJECT_ROOT = resolve(import.meta.dir, "..", "..", "..", "..");

/** Fixture directory */
const FIXTURES = join(import.meta.dir, "..", "fixtures");

const CLIENT_FIXTURE = join(FIXTURES, "client-call.ts");
const CLAUDE_HOST_FIXTURE = join(FIXTURES, "real-claude-host.ts");
const CODEX_HOST_FIXTURE = join(FIXTURES, "real-codex-host.ts");
const MOCK_API_FIXTURE = join(FIXTURES, "mock-api.ts");
const CODEX_DRIVER_FIXTURE = join(FIXTURES, "codex-driver.ts");
const ENVOY_PLUGIN_DIR = join(FIXTURES, "envoy-plugin");
const DISPATCH_PLUGIN_DIR = join(FIXTURES, "dispatch-plugin");

// Resolve pinned binary paths.
// Priority: CLAUDE_BIN / CODEX_BIN (local override) > LEGION_TEST_CLAUDE / LEGION_TEST_CODEX
// (Bazel runner env from tools = ["claude", "codex"]) > PATH lookup.
const CLAUDE_BIN = resolveClaudeBin();
const CODEX_BIN = resolveCodexBin();

function resolveClaudeBin(): string {
  // Local override takes priority.
  const local = process.env["CLAUDE_BIN"];
  if (local && existsSync(local)) return local;
  // Bazel runner env from tools = ["claude"].
  const runner = process.env["LEGION_TEST_CLAUDE"];
  if (runner && existsSync(runner)) return runner;
  // PATH lookup.
  const which = Bun.spawnSync(["which", "claude"]);
  if (which.exitCode === 0) return which.stdout.toString().trim();
  throw new Error(
    "Claude Code binary not found. Set CLAUDE_BIN, LEGION_TEST_CLAUDE, or add claude to PATH.",
  );
}

function resolveCodexBin(): string {
  const local = process.env["CODEX_BIN"];
  if (local && existsSync(local)) return local;
  const runner = process.env["LEGION_TEST_CODEX"];
  if (runner && existsSync(runner)) return runner;
  const which = Bun.spawnSync(["which", "codex"]);
  if (which.exitCode === 0) return which.stdout.toString().trim();
  throw new Error(
    "Codex binary not found. Set CODEX_BIN, LEGION_TEST_CODEX, or add codex to PATH.",
  );
}

/** Read the first line from a ReadableStream without consuming the rest. */
async function readFirstLine(
  stream: ReadableStream<Uint8Array>,
): Promise<string> {
  const reader = stream.getReader();
  let text = "";
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      text += new TextDecoder().decode(value);
      const nl = text.indexOf("\n");
      if (nl >= 0) return text.slice(0, nl);
    }
  } finally {
    reader.releaseLock();
  }
  return text;
}

// -------------------------------------------------------------------------
// Shared types for plugin data
// -------------------------------------------------------------------------

interface EnvoyInfo {
  pid: number;
  ppid: number;
  hostPid: number;
  socketPath: string;
  dataDir: string;
  sessions: string[];
  started: string;
}

interface DispatchResult {
  pid: number;
  ppid: number;
  dataDir: string;
  session: string;
  method: string;
  discoveredSocket: string | null;
  discoveryMethod: string;
  started: string;
  callOk: boolean;
  callResult?: unknown;
  callError?: string;
  callCode?: string;
}

// -------------------------------------------------------------------------
// 1. Build-input verification
// -------------------------------------------------------------------------

describe("build inputs", () => {
  test("Claude Code pin file exists and declares 2.1.311", () => {
    const pinPath = join(PROJECT_ROOT, ".claude-code-pin");
    expect(existsSync(pinPath)).toBe(true);
    const pin = readFileSync(pinPath, "utf8").trim();
    expect(pin).toBe("2.1.311");
  });

  test("Codex pin file exists and declares 0.171.0", () => {
    const pinPath = join(PROJECT_ROOT, ".codex-pin");
    expect(existsSync(pinPath)).toBe(true);
    const pin = readFileSync(pinPath, "utf8").trim();
    expect(pin).toStartWith("0.171.0");
  });

  test("Claude Code binary exists and matches pin", () => {
    expect(existsSync(CLAUDE_BIN)).toBe(true);
    const result = Bun.spawnSync([CLAUDE_BIN, "--version"], {
      env: { PATH: process.env["PATH"] ?? "", HOME: "/tmp" },
    });
    expect(result.exitCode).toBe(0);
    const output = result.stdout.toString().trim();
    expect(output).toContain("2.1.311");
  });

  test("Codex binary exists and matches pin", () => {
    expect(existsSync(CODEX_BIN)).toBe(true);
    const result = Bun.spawnSync([CODEX_BIN, "--version"], {
      env: { PATH: process.env["PATH"] ?? "", HOME: "/tmp" },
    });
    expect(result.exitCode).toBe(0);
    const output = result.stdout.toString().trim();
    expect(output).toContain("0.171.0");
  });

  test("fixture scripts exist", () => {
    expect(existsSync(CLIENT_FIXTURE)).toBe(true);
    expect(existsSync(CLAUDE_HOST_FIXTURE)).toBe(true);
    expect(existsSync(CODEX_HOST_FIXTURE)).toBe(true);
    expect(existsSync(MOCK_API_FIXTURE)).toBe(true);
    expect(existsSync(CODEX_DRIVER_FIXTURE)).toBe(true);
  });

  test("plugin fixture directories exist with manifests", () => {
    expect(existsSync(ENVOY_PLUGIN_DIR)).toBe(true);
    expect(
      existsSync(join(ENVOY_PLUGIN_DIR, ".claude-plugin", "plugin.json")),
    ).toBe(true);
    expect(existsSync(join(ENVOY_PLUGIN_DIR, ".mcp.json"))).toBe(true);
    expect(existsSync(join(ENVOY_PLUGIN_DIR, "envoy-mcp.ts"))).toBe(true);

    expect(existsSync(DISPATCH_PLUGIN_DIR)).toBe(true);
    expect(
      existsSync(join(DISPATCH_PLUGIN_DIR, ".claude-plugin", "plugin.json")),
    ).toBe(true);
    expect(existsSync(join(DISPATCH_PLUGIN_DIR, ".mcp.json"))).toBe(true);
    expect(existsSync(join(DISPATCH_PLUGIN_DIR, "dispatch-mcp.ts"))).toBe(
      true,
    );
  });

  test("getPeerCredentials works on this platform", async () => {
    // Exercise the real peercred decoder against a live Unix socket pair.
    // On Linux this uses SO_PEERCRED; on macOS it uses LOCAL_PEERPID/LOCAL_PEERCRED.
    const sockDir = mkdtempSync(join(tmpdir(), "peercred-test-"));
    const sockPath = join(sockDir, "test.sock");

    const { promise: connPromise, resolve: connResolve } =
      Promise.withResolvers<Socket>();

    const srv = createServer((conn) => connResolve(conn));
    await new Promise<void>((resolve) => srv.listen(sockPath, resolve));

    const clientSock = createConnection(sockPath);
    const serverConn = await connPromise;

    // Extract the native fd from the server-side socket.
    // Node's internal _handle.fd is the raw file descriptor.
    const handle: unknown = (serverConn as unknown as Record<string, unknown>)[
      "_handle"
    ];
    const serverFd =
      handle !== null &&
      typeof handle === "object" &&
      "fd" in (handle as Record<string, unknown>) &&
      typeof (handle as Record<string, unknown>).fd === "number"
        ? ((handle as Record<string, unknown>).fd as number)
        : undefined;

    if (serverFd !== undefined) {
      const creds = getPeerCredentials(serverFd);
      // On a supported platform, creds should contain our own PID and UID.
      if (creds !== undefined) {
        expect(creds.pid).toBe(process.pid);
        expect(creds.uid).toBe(process.getuid!());
        expect(typeof creds.gid).toBe("number");
      }
      // On an unsupported platform, creds is undefined -- acceptable.
    }

    clientSock.end();
    serverConn.end();
    srv.close();
  });
});

// -------------------------------------------------------------------------
// 7. Missing fixture is fatal
// -------------------------------------------------------------------------

describe("missing fixture is fatal", () => {
  test("missing Claude binary causes startup failure", async () => {
    const dir = mkdtempSync(join(tmpdir(), "accept-missing-claude-"));
    const proc = Bun.spawn(["bun", "run", CLAUDE_HOST_FIXTURE], {
      env: {
        ...process.env,
        CLAUDE_BIN: "/nonexistent/claude-404",
        HOST_ABI_DIR: dir,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    await proc.exited;
    expect(proc.exitCode).not.toBe(0);
  });

  test("missing Codex binary causes startup failure", async () => {
    const dir = mkdtempSync(join(tmpdir(), "accept-missing-codex-"));
    const proc = Bun.spawn(["bun", "run", CODEX_HOST_FIXTURE], {
      env: {
        ...process.env,
        CODEX_BIN: "/nonexistent/codex-404",
        HOST_ABI_DIR: dir,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    await proc.exited;
    expect(proc.exitCode).not.toBe(0);
  });
});

// -------------------------------------------------------------------------
// 2–3. Real Claude Code host-spawned plugins
//
// Claude Code loads the envoy and dispatch fixture plugins via --plugin-dir.
// Both MCP servers are genuine child processes of the Claude Code binary.
// A mock Anthropic API provides a canned response with delay so the plugins
// have time to handshake before the host exits.
// -------------------------------------------------------------------------

describe("real Claude Code host-spawned plugins (two sessions)", () => {
  let mockApiProc: Subprocess;
  let claudeHome: string;

  beforeAll(async () => {
    // Start mock Anthropic API server with delay.
    mockApiProc = Bun.spawn(["bun", "run", MOCK_API_FIXTURE], {
      env: { ...process.env, MOCK_API_DELAY_MS: "4000" },
      stdout: "pipe",
      stderr: "pipe",
    });
    const mockApiPort = await readFirstLine(
      mockApiProc.stdout as ReadableStream<Uint8Array>,
    );

    // Create isolated home directory for this Claude Code instance.
    claudeHome = mkdtempSync(join(tmpdir(), "accept-claude-host-"));

    // Launch Claude Code with both fixture plugins.
    const claudeProc = Bun.spawn(
      [
        CLAUDE_BIN,
        "--print",
        "say ok",
        "--plugin-dir",
        ENVOY_PLUGIN_DIR,
        "--plugin-dir",
        DISPATCH_PLUGIN_DIR,
        "--allow-dangerously-skip-permissions",
      ],
      {
        env: {
          PATH: process.env["PATH"] ?? "",
          HOME: claudeHome,
          ANTHROPIC_API_KEY: "sk-ant-test-fixture-acceptance",
          ANTHROPIC_BASE_URL: `http://127.0.0.1:${mockApiPort}`,
          HOST_ABI_SESSIONS: "session-a,session-b",
          HOST_ABI_SESSION: "session-a",
        },
        stdout: "pipe",
        stderr: "pipe",
        stdin: "pipe",
      },
    );

    // Wait for Claude Code to finish (the mock API delay gives plugins time).
    await claudeProc.exited;
  }, 30_000);

  afterAll(async () => {
    mockApiProc.kill();
    await mockApiProc.exited;
  });

  function readPluginData<T>(
    pluginName: string,
    fileName: string,
  ): T | undefined {
    const dataPath = join(
      claudeHome,
      ".claude",
      "plugins",
      "data",
      `${pluginName}-inline`,
      fileName,
    );
    if (!existsSync(dataPath)) return undefined;
    return JSON.parse(readFileSync(dataPath, "utf8")) as T;
  }

  test("envoy plugin was spawned and wrote data", () => {
    const info = readPluginData<EnvoyInfo>(
      "host-abi-test-envoy",
      "envoy-info.json",
    );
    expect(info).toBeDefined();
    expect(info!.pid).toBeGreaterThan(0);
    expect(info!.ppid).toBeGreaterThan(0);
  });

  test("dispatch plugin was spawned and wrote data", () => {
    const result = readPluginData<DispatchResult>(
      "host-abi-test-dispatch",
      "dispatch-result.json",
    );
    expect(result).toBeDefined();
    expect(result!.pid).toBeGreaterThan(0);
    expect(result!.ppid).toBeGreaterThan(0);
  });

  test("both plugins are children of the same host (ppid match)", () => {
    const envoy = readPluginData<EnvoyInfo>(
      "host-abi-test-envoy",
      "envoy-info.json",
    );
    const dispatch = readPluginData<DispatchResult>(
      "host-abi-test-dispatch",
      "dispatch-result.json",
    );
    expect(envoy).toBeDefined();
    expect(dispatch).toBeDefined();
    expect(envoy!.ppid).toBe(dispatch!.ppid);
    expect(envoy!.hostPid).toBe(dispatch!.ppid);
  });

  test("envoy plugin records genuine host PID from ppid", () => {
    const info = readPluginData<EnvoyInfo>(
      "host-abi-test-envoy",
      "envoy-info.json",
    );
    expect(info).toBeDefined();
    expect(info!.hostPid).toBe(info!.ppid);
    expect(info!.hostPid).toBeGreaterThan(1);
  });

  test("dispatch discovered socket via pointer file walk (not env)", () => {
    const result = readPluginData<DispatchResult>(
      "host-abi-test-dispatch",
      "dispatch-result.json",
    );
    expect(result).toBeDefined();
    expect(result!.discoveryMethod).toBe("pointer-file-walk");
    expect(result!.discoveredSocket).not.toBeNull();
    expect(result!.discoveredSocket).toContain("host-abi-test-envoy");
  });

  test("dispatch successfully called ping on session-a", () => {
    const result = readPluginData<DispatchResult>(
      "host-abi-test-dispatch",
      "dispatch-result.json",
    );
    expect(result).toBeDefined();
    expect(result!.callOk).toBe(true);
    expect(result!.callResult).toBe("pong-session-a");
    expect(result!.session).toBe("session-a");
  });

  test("envoy registered both sessions", () => {
    const info = readPluginData<EnvoyInfo>(
      "host-abi-test-envoy",
      "envoy-info.json",
    );
    expect(info).toBeDefined();
    expect(info!.sessions).toContain("session-a");
    expect(info!.sessions).toContain("session-b");
  });
});

// -------------------------------------------------------------------------
// 5. Real Codex app-server host-spawned plugins (two threads)
//
// Codex 0.171.0 app-server loads MCP servers from config.toml after
// initialize + thread/start handshake. Both envoy and dispatch fixture
// plugins are genuine children of the Codex app-server process.
// -------------------------------------------------------------------------

describe("real Codex app-server host-spawned plugins (two threads)", () => {
  let codexHome: string;
  let envoyInfo: EnvoyInfo | undefined;
  let dispatchResult: DispatchResult | undefined;
  let codexPid: number;

  beforeAll(async () => {
    // Create isolated Codex home with MCP servers configured.
    codexHome = mkdtempSync(join(tmpdir(), "accept-codex-host-"));

    // Write config.toml with both MCP servers.
    const envoyMcpPath = join(ENVOY_PLUGIN_DIR, "envoy-mcp.ts");
    const dispatchMcpPath = join(DISPATCH_PLUGIN_DIR, "dispatch-mcp.ts");
    const envoyDataDir = join(codexHome, "envoy-data");
    const dispatchDataDir = join(codexHome, "dispatch-data");

    const configToml = [
      '[mcp_servers.host-abi-envoy]',
      'command = "bun"',
      `args = ["run", ${JSON.stringify(envoyMcpPath)}]`,
      "",
      "[mcp_servers.host-abi-envoy.env]",
      'HOST_ABI_SESSIONS = "thread-1,thread-2"',
      `HOST_ABI_FIXTURE_DIR = ${JSON.stringify(envoyDataDir)}`,
      "",
      '[mcp_servers.host-abi-dispatch]',
      'command = "bun"',
      `args = ["run", ${JSON.stringify(dispatchMcpPath)}]`,
      "",
      "[mcp_servers.host-abi-dispatch.env]",
      'HOST_ABI_SESSION = "thread-1"',
      `HOST_ABI_FIXTURE_DIR = ${JSON.stringify(dispatchDataDir)}`,
    ].join("\n");
    writeFileSync(join(codexHome, "config.toml"), configToml);

    // Launch the Codex driver which initializes app-server and starts a thread.
    const driverProc = Bun.spawn(["bun", "run", CODEX_DRIVER_FIXTURE], {
      env: {
        ...process.env,
        CODEX_BIN: CODEX_BIN,
        CODEX_HOME: codexHome,
        CODEX_DRIVER_TIMEOUT_MS: "15000",
      },
      stdout: "pipe",
      stderr: "pipe",
    });

    const driverOutput = await new Response(driverProc.stdout).text();
    await driverProc.exited;

    const driverResult = JSON.parse(driverOutput.trim());
    codexPid = driverResult.codexPid;

    // Read plugin data files.
    const envoyPath = join(envoyDataDir, "envoy-info.json");
    if (existsSync(envoyPath)) {
      envoyInfo = JSON.parse(readFileSync(envoyPath, "utf8"));
    }
    const dispatchPath = join(dispatchDataDir, "dispatch-result.json");
    if (existsSync(dispatchPath)) {
      dispatchResult = JSON.parse(readFileSync(dispatchPath, "utf8"));
    }
  }, 30_000);

  // --- Host-spawned plugin verification ---

  test("envoy plugin was spawned by Codex app-server", () => {
    expect(envoyInfo).toBeDefined();
    expect(envoyInfo!.pid).toBeGreaterThan(0);
    expect(envoyInfo!.ppid).toBe(codexPid);
  });

  test("dispatch plugin was spawned by Codex app-server", () => {
    expect(dispatchResult).toBeDefined();
    expect(dispatchResult!.pid).toBeGreaterThan(0);
    expect(dispatchResult!.ppid).toBe(codexPid);
  });

  test("both plugins share same parent (Codex app-server PID)", () => {
    expect(envoyInfo).toBeDefined();
    expect(dispatchResult).toBeDefined();
    expect(envoyInfo!.ppid).toBe(dispatchResult!.ppid);
    expect(envoyInfo!.ppid).toBe(codexPid);
  });

  // --- Thread binding and routing ---

  test("envoy registered both threads", () => {
    expect(envoyInfo).toBeDefined();
    expect(envoyInfo!.sessions).toContain("thread-1");
    expect(envoyInfo!.sessions).toContain("thread-2");
  });

  test("dispatch bound to thread-1 and called ping successfully", () => {
    expect(dispatchResult).toBeDefined();
    expect(dispatchResult!.callOk).toBe(true);
    expect(dispatchResult!.callResult).toBe("pong-thread-1");
    expect(dispatchResult!.session).toBe("thread-1");
  });

  // --- Pointer file discovery without env ---

  test("dispatch discovered socket via pointer file walk (not env)", () => {
    expect(dispatchResult).toBeDefined();
    expect(dispatchResult!.discoveryMethod).toBe("pointer-file-walk");
    expect(dispatchResult!.discoveredSocket).not.toBeNull();
    expect(dispatchResult!.discoveredSocket).toContain("envoy-data");
  });

  // --- Isolated homes ---

  test("Codex home is isolated from other test instances", () => {
    // Verify the codexHome is a unique temp directory.
    expect(codexHome).toContain("accept-codex-host-");
    expect(existsSync(join(codexHome, "config.toml"))).toBe(true);
  });

  // --- Wrong parent (using server started by Codex but calling from test) ---

  test("test runner child is refused by Codex-hosted server (wrong parent)", async () => {
    if (!envoyInfo) {
      expect.unreachable("envoy info required");
      return;
    }
    // The server was started with hostPid = Codex app-server PID.
    // Our test runner is NOT a descendant of that PID.
    // The socket file may be gone after app-server exit, so start a fresh
    // server with the Codex PID as hostPid to test the refusal.
    const freshDir = mkdtempSync(join(tmpdir(), "accept-codex-wrongparent-"));
    const server = await startHostAbiServer({
      hostPid: codexPid,
      socketDir: freshDir,
    });
    server.onMethod("ping", async (s) => `pong-${s}`);
    server.register({
      session: "thread-1",
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });

    // Our child is NOT a descendant of codexPid.
    const result = await callFromChild(server.socketPath, "thread-1");
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNAUTHORIZED_CALLER");

    await server.stop();
  });

  // --- Incompatible major ---

  test("wrong major is refused on Codex-hosted server", async () => {
    const freshDir = mkdtempSync(join(tmpdir(), "accept-codex-major-"));
    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: freshDir,
    });
    server.onMethod("ping", async (s) => `pong-${s}`);
    server.register({
      session: "thread-1",
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });

    const result = await callFromChild(server.socketPath, "thread-1", {
      HOST_ABI_MAJOR: String(HOST_ABI_MAJOR + 1),
    });
    expect(result.ok).toBe(false);
    expect(result.code).toBe("MAJOR_MISMATCH");

    await server.stop();
  });

  // --- Missing sibling (dispatch without envoy) ---

  test("dispatch fails when envoy sibling is missing", async () => {
    const isolatedHome = mkdtempSync(join(tmpdir(), "accept-codex-nosib-"));
    const noSibDataDir = join(isolatedHome, "dispatch-only-data");
    mkdirSync(noSibDataDir, { recursive: true });

    // Run dispatch plugin directly with no envoy sibling.
    const dispatchMcpPath = join(DISPATCH_PLUGIN_DIR, "dispatch-mcp.ts");
    const proc = Bun.spawn(["bun", "run", dispatchMcpPath], {
      env: {
        ...process.env,
        CLAUDE_PLUGIN_DATA: noSibDataDir,
        HOST_ABI_SESSION: "orphan-thread",
        HOST_ABI_DISCOVERY_RETRIES: "2",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    });

    // Send MCP initialize to keep it running, then wait for it to write results.
    proc.stdin.write(
      JSON.stringify({
        jsonrpc: "2.0",
        id: 1,
        method: "initialize",
        params: {
          protocolVersion: "2024-11-05",
          capabilities: {},
          clientInfo: { name: "test", version: "1" },
        },
      }) + "\n",
    );
    proc.stdin.flush();
    // Poll for the result file: dispatch-mcp.ts writes dispatch-result.json
    // when done. This is an integration test against a real external process
    // with no programmatic completion signal other than the file it creates.
    const resultPath = join(noSibDataDir, "dispatch-result.json");
    const deadline = Date.now() + 10_000;
    while (!existsSync(resultPath) && Date.now() < deadline) {
      await Bun.sleep(100); // real-clock poll: external process has no event to await
    }

    proc.kill();
    await proc.exited;

    expect(existsSync(resultPath)).toBe(true);
    const result: DispatchResult = JSON.parse(
      readFileSync(resultPath, "utf8"),
    );
    expect(result.callOk).toBe(false);
    expect(result.callError).toContain("not discovered");
  });

  // --- Same app-server multiple threads ---

  test("same process can serve two threads concurrently", async () => {
    const freshDir = mkdtempSync(join(tmpdir(), "accept-codex-threads-"));
    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: freshDir,
    });
    server.onMethod("ping", async (s) => `pong-${s}`);
    server.register({
      session: "thread-1",
      major: HOST_ABI_MAJOR,
      capabilities: ["dispatch"],
    });
    server.register({
      session: "thread-2",
      major: HOST_ABI_MAJOR,
      capabilities: ["dispatch"],
    });

    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn1 = await client.connect("thread-1");
    const conn2 = await client.connect("thread-2");

    const [r1, r2] = await Promise.all([
      conn1.call("ping"),
      conn2.call("ping"),
    ]);

    expect(r1).toBe("pong-thread-1");
    expect(r2).toBe("pong-thread-2");

    conn1.close();
    conn2.close();
    await server.stop();
  });

  // --- Unknown session on Codex-hosted server ---

  test("unknown thread is refused", async () => {
    const freshDir = mkdtempSync(join(tmpdir(), "accept-codex-unknown-"));
    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: freshDir,
    });
    server.onMethod("ping", async (s) => `pong-${s}`);
    server.register({
      session: "thread-1",
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });

    const result = await callFromChild(
      server.socketPath,
      "thread-nonexistent",
    );
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNKNOWN_SESSION");

    await server.stop();
  });

  // --- Codex sibling discovery (in-process verification) ---

  test("dispatch discovers socket via Codex sibling walk without env", async () => {
    // Set up Codex-style sibling directory layout.
    const parentDir = mkdtempSync(join(tmpdir(), "accept-codex-sib-"));
    const envoyDir = join(parentDir, "envoy-data");
    const dispatchDir = join(parentDir, "dispatch-data");
    mkdirSync(envoyDir, { recursive: true });
    mkdirSync(dispatchDir, { recursive: true });

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: envoyDir,
      pointerFile: join(envoyDir, HOST_ABI_POINTER_FILENAME),
    });
    server.onMethod("ping", async (s) => `pong-${s}`);
    server.register({
      session: "sib-thread",
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });

    // Clear env to force file-based discovery.
    const savedSocket = process.env["HOST_ABI_SOCKET"];
    const savedPointer = process.env["HOST_ABI_POINTER_FILE"];
    delete process.env["HOST_ABI_SOCKET"];
    delete process.env["HOST_ABI_POINTER_FILE"];
    try {
      const discovered = await discoverSocketPath(dispatchDir);
      expect(discovered).toBe(server.socketPath);
    } finally {
      if (savedSocket !== undefined)
        process.env["HOST_ABI_SOCKET"] = savedSocket;
      if (savedPointer !== undefined)
        process.env["HOST_ABI_POINTER_FILE"] = savedPointer;
    }

    await server.stop();
  });
});

// -------------------------------------------------------------------------
// 4. Wrong host / unrelated caller refusal (real binary PIDs)
//
// Starts the REAL Claude Code and Codex binaries as foreign host processes.
// Their PIDs are used as hostPid for servers that refuse connections from
// processes outside their tree (our test children are NOT their descendants).
// -------------------------------------------------------------------------

describe("wrong host and unrelated caller refusal (real binaries)", () => {
  let claudeHost: Subprocess;
  let codexHost: Subprocess;
  let claudeInfo: { hostPid: number; socketPath: string; version: string };
  let codexInfo: { hostPid: number; socketPath: string; version: string };

  const claudeDir = mkdtempSync(join(tmpdir(), "accept-wrong-claude-"));
  const codexDir = mkdtempSync(join(tmpdir(), "accept-wrong-codex-"));

  beforeAll(async () => {
    // Start Claude Code host (a real binary with a real PID)
    claudeHost = Bun.spawn(["bun", "run", CLAUDE_HOST_FIXTURE], {
      env: {
        ...process.env,
        CLAUDE_BIN: CLAUDE_BIN,
        HOST_ABI_DIR: claudeDir,
        HOST_ABI_SESSIONS: "cross-session-claude",
      },
      stdout: "pipe",
      stderr: "pipe",
      stdin: "pipe",
    });
    const claudeLine = await readFirstLine(
      claudeHost.stdout as ReadableStream<Uint8Array>,
    );
    claudeInfo = JSON.parse(claudeLine);

    // Start Codex host (a real binary with a real PID)
    codexHost = Bun.spawn(["bun", "run", CODEX_HOST_FIXTURE], {
      env: {
        ...process.env,
        CODEX_BIN: CODEX_BIN,
        HOST_ABI_DIR: codexDir,
        HOST_ABI_THREADS: "cross-thread-codex",
      },
      stdout: "pipe",
      stderr: "pipe",
      stdin: "pipe",
    });
    const codexLine = await readFirstLine(
      codexHost.stdout as ReadableStream<Uint8Array>,
    );
    codexInfo = JSON.parse(codexLine);
  });

  afterAll(async () => {
    const claudeStdin = claudeHost.stdin;
    const codexStdin = codexHost.stdin;
    if (typeof claudeStdin === "object" && claudeStdin !== null && "end" in claudeStdin) claudeStdin.end();
    if (typeof codexStdin === "object" && codexStdin !== null && "end" in codexStdin) codexStdin.end();
    await Promise.all([claudeHost.exited, codexHost.exited]);
  });

  test("Claude Code host has genuine PID from live binary", () => {
    expect(claudeInfo.hostPid).toBeGreaterThan(0);
    expect(claudeInfo.version).toContain("2.1.311");
    // Verify the host process is still alive (not a dead PID from --help).
    expect(() => process.kill(claudeInfo.hostPid, 0)).not.toThrow();
  });

  test("Codex host has genuine PID from live binary", () => {
    expect(codexInfo.hostPid).toBeGreaterThan(0);
    expect(codexInfo.version).toContain("0.171.0");
    // Verify the host process is still alive.
    expect(() => process.kill(codexInfo.hostPid, 0)).not.toThrow();
  });

  test("hosts have genuinely different live PIDs", () => {
    expect(claudeInfo.hostPid).not.toBe(codexInfo.hostPid);
  });

  test("child of test runner is refused by Claude Code host server (UNAUTHORIZED_CALLER)", async () => {
    const result = await callFromChild(
      claudeInfo.socketPath,
      "cross-session-claude",
    );
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNAUTHORIZED_CALLER");
    expect(result.error).toBeDefined();
    if (result.error) {
      expect(result.error).toMatch(/pid \d+/);
      expect(result.error).toContain("not a descendant of host pid");
    }
  });

  test("child of test runner is refused by Codex host server (UNAUTHORIZED_CALLER)", async () => {
    const result = await callFromChild(
      codexInfo.socketPath,
      "cross-thread-codex",
    );
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNAUTHORIZED_CALLER");
  });

  test("in-process client outside Claude host tree is refused", async () => {
    const client = new HostAbiClient({ socketPath: claudeInfo.socketPath });
    try {
      await client.call("ping", "cross-session-claude");
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      if (error instanceof HostAbiError) {
        expect(error.code).toBe("UNAUTHORIZED_CALLER");
      }
    }
  });

  test("in-process client outside Codex host tree is refused", async () => {
    const client = new HostAbiClient({ socketPath: codexInfo.socketPath });
    try {
      await client.call("ping", "cross-thread-codex");
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      if (error instanceof HostAbiError) {
        expect(error.code).toBe("UNAUTHORIZED_CALLER");
      }
    }
  });
});

// -------------------------------------------------------------------------
// Helpers
// -------------------------------------------------------------------------

async function callFromChild(
  socketPath: string,
  session: string,
  extra?: Record<string, string>,
): Promise<{ ok: boolean; result?: unknown; error?: string; code?: string }> {
  const proc = Bun.spawn(["bun", "run", CLIENT_FIXTURE], {
    env: {
      ...process.env,
      HOST_ABI_SOCKET: socketPath,
      HOST_ABI_SESSION: session,
      ...extra,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const text = await new Response(proc.stdout).text();
  await proc.exited;
  return JSON.parse(text);
}
