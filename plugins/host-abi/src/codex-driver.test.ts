import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const DRIVER = join(import.meta.dir, "..", "test", "fixtures", "codex-driver.ts");

interface DriverResult {
  codexPid: number;
  initResponse?: unknown;
  threadResponse?: unknown;
  missingFiles?: string[];
  error?: string;
  rpcError?: { code: number; message: string };
}

/** Build a tiny script that acts as a fake codex app-server --stdio. */
function writeFake(
  dir: string,
  behavior: {
    /** JSON-RPC responses to send, keyed by request id */
    responses?: Record<string, unknown>;
    /** files to write (path -> content) after receiving thread/start */
    files?: Record<string, string>;
    /** exit before responding */
    exitEarly?: boolean;
    /** delay in ms before writing files */
    fileDelayMs?: number;
  }
): string {
  const scriptPath = join(dir, "fake-codex.ts");
  const responseMap = behavior.responses ?? {};
  const filesToWrite = behavior.files ?? {};
  const exitEarly = behavior.exitEarly ?? false;
  const fileDelayMs = behavior.fileDelayMs ?? 0;

  const script = `
import { writeFileSync, mkdirSync } from "node:fs";
import { dirname } from "node:path";

const responses = ${JSON.stringify(responseMap)};
const filesToWrite = ${JSON.stringify(filesToWrite)};
const exitEarly = ${JSON.stringify(exitEarly)};
const fileDelayMs = ${JSON.stringify(fileDelayMs)};

if (exitEarly) {
  process.exit(0);
}

let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buffer += chunk;
  let nl = buffer.indexOf("\\n");
  while (nl >= 0) {
    const line = buffer.slice(0, nl).trim();
    buffer = buffer.slice(nl + 1);
    if (line.length > 0) {
      try {
        const msg = JSON.parse(line);
        const id = String(msg.id);
        if (responses[id] !== undefined) {
          process.stdout.write(JSON.stringify(responses[id]) + "\\n");

          // After responding to id=2 (thread/start), write files
          if (id === "2" && Object.keys(filesToWrite).length > 0) {
            const writeFiles = () => {
              for (const [path, content] of Object.entries(filesToWrite)) {
                mkdirSync(dirname(path), { recursive: true });
                writeFileSync(path, content);
              }
            };
            if (fileDelayMs > 0) {
              setTimeout(writeFiles, fileDelayMs);
            } else {
              writeFiles();
            }
          }
        }
      } catch {}
    }
    nl = buffer.indexOf("\\n");
  }
});
process.stdin.resume();
`;
  writeFileSync(scriptPath, script);
  return scriptPath;
}

async function runDriver(env: Record<string, string>): Promise<DriverResult> {
  const proc = Bun.spawn(["bun", "run", DRIVER], {
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });

  const output = await new Response(proc.stdout).text();
  await proc.exited;

  return JSON.parse(output.trim()) as DriverResult;
}

let tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
  const dir = mkdtempSync(join(tmpdir(), prefix));
  tempDirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of tempDirs) {
    rmSync(dir, { recursive: true, force: true });
  }
  tempDirs = [];
});

describe("codex-driver", () => {
  test("succeeds with valid responses and expected files", async () => {
    const workDir = makeTempDir("driver-ok-");
    const codexHome = makeTempDir("driver-home-");
    const fileA = join(workDir, "envoy-info.json");
    const fileB = join(workDir, "dispatch-result.json");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: { serverInfo: { name: "fake" } } },
        "2": { jsonrpc: "2.0", id: 2, result: { id: "thread-abc" } },
      },
      files: {
        [fileA]: JSON.stringify({ pid: 1, ppid: 2 }),
        [fileB]: JSON.stringify({ pid: 3, ppid: 2 }),
      },
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "3000",
      CODEX_DRIVER_EXPECTED_FILES: [fileA, fileB].join(","),
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toBeUndefined();
    expect(result.codexPid).toBeGreaterThan(0);
    expect(result.missingFiles).toBeUndefined();
  });

  test("reports error when initialize returns JSON-RPC error", async () => {
    const workDir = makeTempDir("driver-initerr-");
    const codexHome = makeTempDir("driver-home-");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": {
          jsonrpc: "2.0",
          id: 1,
          error: { code: -32600, message: "invalid request" },
        },
      },
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toContain("initialize");
    expect(result.error).toContain("server error");
    expect(result.error).toContain("-32600");
    expect(result.rpcError).toBeDefined();
    expect(result.rpcError?.code).toBe(-32600);
  });

  test("reports error when thread/start returns JSON-RPC error", async () => {
    const workDir = makeTempDir("driver-threaderr-");
    const codexHome = makeTempDir("driver-home-");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: { serverInfo: { name: "fake" } } },
        "2": {
          jsonrpc: "2.0",
          id: 2,
          error: { code: -32001, message: "thread creation failed" },
        },
      },
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toContain("thread/start");
    expect(result.error).toContain("server error");
    expect(result.rpcError?.code).toBe(-32001);
  });

  test("reports error when thread/start result is null", async () => {
    const workDir = makeTempDir("driver-nullthread-");
    const codexHome = makeTempDir("driver-home-");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: { serverInfo: { name: "fake" } } },
        "2": { jsonrpc: "2.0", id: 2, result: null },
      },
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toContain("thread/start");
    expect(result.error).toContain("no result");
  });

  test("reports error when process exits before responding", async () => {
    const workDir = makeTempDir("driver-exit-");
    const codexHome = makeTempDir("driver-home-");

    const fakePath = writeFake(workDir, { exitEarly: true });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toContain("exited");
  });

  test("reports missing files when they are not written", async () => {
    const workDir = makeTempDir("driver-nofiles-");
    const codexHome = makeTempDir("driver-home-");
    const fileA = join(workDir, "sub", "envoy-info.json");
    const fileB = join(workDir, "sub", "dispatch-result.json");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: { serverInfo: { name: "fake" } } },
        "2": { jsonrpc: "2.0", id: 2, result: { id: "thread-abc" } },
      },
      // No files written
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "1000",
      CODEX_DRIVER_EXPECTED_FILES: [fileA, fileB].join(","),
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toBeUndefined();
    expect(result.missingFiles).toBeDefined();
    expect(result.missingFiles).toContain(fileA);
    expect(result.missingFiles).toContain(fileB);
  });

  test("waits for files written after a delay", async () => {
    const workDir = makeTempDir("driver-delayed-");
    const codexHome = makeTempDir("driver-home-");
    const fileA = join(workDir, "envoy-info.json");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: { serverInfo: { name: "fake" } } },
        "2": { jsonrpc: "2.0", id: 2, result: { id: "thread-abc" } },
      },
      files: {
        [fileA]: JSON.stringify({ delayed: true }),
      },
      fileDelayMs: 200,
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "3000",
      CODEX_DRIVER_EXPECTED_FILES: fileA,
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toBeUndefined();
    expect(result.missingFiles).toBeUndefined();
    expect(existsSync(fileA)).toBe(true);
  });

  test("does not expose stderr in output", async () => {
    const workDir = makeTempDir("driver-stderr-");
    const codexHome = makeTempDir("driver-home-");

    const fakePath = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: { serverInfo: { name: "fake" } } },
        "2": { jsonrpc: "2.0", id: 2, result: { id: "thread-abc" } },
      },
    });

    const result = await runDriver({
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
      CODEX_DRIVER_CMD: `bun,run,${fakePath}`,
    });

    expect(result.error).toBeUndefined();
    // stderr field should not be present
    expect("stderr" in result).toBe(false);
  });
});
